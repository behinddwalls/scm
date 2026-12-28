// Package server serves the scm API over HTTP.
//
// It is what a main package builds on: cmd/scmd wires the stores that come with
// scm into it, and a program with stores of its own can do the same.
package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/behinddwalls/scm/api/scm/v1/scmv1connect"
	"github.com/behinddwalls/scm/extension/auth"
	"github.com/behinddwalls/scm/extension/blobstore"
	"github.com/behinddwalls/scm/extension/refstore"
	"github.com/behinddwalls/scm/internal/repo"
)

const (
	maxMessageSize     = 64 << 20
	defaultMaxBlobSize = 2 << 30
	// shutdownTime is how long requests in progress get to finish. Container
	// runtimes kill a process 10 seconds after asking it to stop.
	shutdownTime = 8 * time.Second
)

// Options are the server's dependencies and settings.
type Options struct {
	Blobs blobstore.Factory
	Refs  refstore.Factory
	Auth  auth.Provider
	// Logger defaults to slog.Default.
	Logger *slog.Logger
	// MaxBlobSize is the largest file accepted, in bytes. It defaults to 2 GiB.
	MaxBlobSize int64
	// Version is shown to clients.
	Version string
	// Tracers and Meters receive spans and metrics. Without them, there are
	// none.
	Tracers trace.TracerProvider
	Meters  metric.MeterProvider
}

// Server is the API's HTTP handler.
type Server struct {
	options  Options
	measure  *telemetry
	repos    *repo.Service
	mux      *http.ServeMux
	stopping atomic.Bool
}

// New returns a Server.
func New(o Options) (*Server, error) {
	if o.Blobs == nil || o.Refs == nil || o.Auth == nil {
		return nil, errors.New("server: Blobs, Refs and Auth are required")
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.MaxBlobSize == 0 {
		o.MaxBlobSize = defaultMaxBlobSize
	}
	if o.Tracers == nil {
		o.Tracers = tracenoop.NewTracerProvider()
	}
	if o.Meters == nil {
		o.Meters = metricnoop.NewMeterProvider()
	}
	measure, err := newTelemetry(o.Tracers, o.Meters)
	if err != nil {
		return nil, fmt.Errorf("server: %w", err)
	}
	repos, err := repo.NewService(repo.Options{
		Blobs: measuredBlobs{o.Blobs, measure}, Refs: measuredRefs{o.Refs, measure},
		Logger: o.Logger, Meters: o.Meters, MaxBlobSize: o.MaxBlobSize,
	})
	if err != nil {
		return nil, fmt.Errorf("server: %w", err)
	}
	s := &Server{options: o, measure: measure, repos: repos, mux: http.NewServeMux()}
	handlerOptions := []connect.HandlerOption{
		connect.WithReadMaxBytes(maxMessageSize),
		connect.WithSendMaxBytes(maxMessageSize),
		connect.WithInterceptors(&interceptor{logger: o.Logger, measure: measure}),
	}
	mount := func(path string, h http.Handler) { s.mux.Handle(path, s.authenticate(h)) }
	mount(scmv1connect.NewServerServiceHandler(s, handlerOptions...))
	mount(scmv1connect.NewBlobServiceHandler(s, handlerOptions...))
	mount(scmv1connect.NewChangesetServiceHandler(s, handlerOptions...))
	mount(scmv1connect.NewFileServiceHandler(s, handlerOptions...))
	mount(scmv1connect.NewRefServiceHandler(s, handlerOptions...))
	mount(scmv1connect.NewImportServiceHandler(s, handlerOptions...))
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok") })
	s.mux.HandleFunc("GET /readyz", s.serveReady)
	return s, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.mux.ServeHTTP(w, r) }

// Run serves on a listener until ctx ends. It then takes no more requests and
// gives those in progress a few seconds to finish.
func (s *Server) Run(ctx context.Context, l net.Listener) error {
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true) // lets one connection carry many streams
	h := &http.Server{
		Handler:           s,
		Protocols:         protocols,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		ErrorLog:          slog.NewLogLogger(s.options.Logger.Handler(), slog.LevelWarn),
	}
	failed := make(chan error, 1)
	go func() { failed <- h.Serve(l) }()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	s.stopping.Store(true)
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTime)
	defer cancel()
	if err := h.Shutdown(stopCtx); err != nil {
		// Long transfers are cut off, and their clients start them again.
		s.options.Logger.Warn("stopping with requests still in progress", "error", err)
		return h.Close()
	}
	return nil
}

// readyRepo is a name that no repository can have, because of its first
// character. It lets the readiness check use the stores as they are.
const readyRepo = "_ready"

func (s *Server) serveReady(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if err := s.ready(ctx); err != nil {
		s.options.Logger.WarnContext(ctx, "not ready", "error", err)
		http.Error(w, "not ready", http.StatusServiceUnavailable)
		return
	}
	fmt.Fprintln(w, "ok")
}

// ready checks that both stores answer, by asking for something that is not
// there.
func (s *Server) ready(ctx context.Context) error {
	if s.stopping.Load() {
		return errors.New("the server is stopping")
	}
	blobs, err := s.options.Blobs.For(blobstore.Config{Repo: readyRepo})
	if err == nil {
		_, err = blobs.Stat(ctx, "ready")
	}
	if !errors.Is(err, blobstore.ErrNotFound) {
		return fmt.Errorf("blob store: %w", err)
	}
	refs, err := s.options.Refs.For(refstore.Config{Repo: readyRepo})
	if err == nil {
		_, err = refs.Get(ctx, "ready")
	}
	if !errors.Is(err, refstore.ErrNotFound) {
		return fmt.Errorf("ref store: %w", err)
	}
	return nil
}

// call is what is known about the call in progress. It is kept in the context.
type call struct {
	caller auth.Identity
	repo   string // set by open
}

type callKey struct{}

func callOf(ctx context.Context) *call {
	if c, ok := ctx.Value(callKey{}).(*call); ok {
		return c
	}
	return &call{}
}

// authenticate finds out who is calling before anything reads the request's
// body, and refuses those it does not know.
func (s *Server) authenticate(next http.Handler) http.Handler {
	errorWriter := connect.NewErrorWriter()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		if !strings.EqualFold(scheme, "Bearer") {
			token = ""
		}
		caller, err := auth.Identity{}, auth.ErrUnauthenticated
		if token != "" {
			caller, err = s.options.Auth.Authenticate(r.Context(), token)
		}
		if err != nil {
			ctx, _ := s.measure.startCall(r.Context(), r.Header, r.URL.Path)
			told := toConnectError(ctx, err)
			s.measure.endCall(ctx, r.URL.Path, "", time.Since(start), told)
			s.options.Logger.WarnContext(ctx, "refused", "procedure", r.URL.Path, "address", r.RemoteAddr, "code", told.Code().String(), "error", err)
			errorWriter.Write(w, r, told)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callKey{}, &call{caller: caller})))
	})
}

// open returns a repository if the caller has at least the given access.
func (s *Server) open(ctx context.Context, name string, need auth.Access) (*repo.Repo, repo.Person, error) {
	if err := repo.ValidateRepoName(name); err != nil {
		return nil, repo.Person{}, err
	}
	c := callOf(ctx)
	c.repo = name
	caller := c.caller
	have, err := s.options.Auth.Access(ctx, caller, name)
	if err != nil {
		return nil, repo.Person{}, fmt.Errorf("look up access: %w", err)
	}
	if have < need {
		return nil, repo.Person{}, connect.NewError(connect.CodePermissionDenied,
			fmt.Errorf("%s may not do this in repository %s", caller.Name, name))
	}
	r, err := s.repos.Repo(name)
	return r, repo.Person{Name: caller.Name, Email: caller.Email}, err
}
