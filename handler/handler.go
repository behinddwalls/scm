// Package handler serves the scm API, as an http.Handler for a server of yours.
//
// It identifies callers by their access token, which it passes to the
// auth.Provider that it is given. Listening, TLS, health checks and stopping are
// left to the program around it, and example/scm-server shows one way to do them.
//
// The scm client works over HTTP/1. gRPC clients need HTTP/2, which a Go server
// without TLS serves only if its Protocols allow it.
package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"connectrpc.com/connect"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/behinddwalls/scm/api/scm/v1/scmv1connect"
	"github.com/behinddwalls/scm/extension/auth"
	"github.com/behinddwalls/scm/repo"
)

const maxMessageSize = 64 << 20

// Options are what the API needs from the program that serves it.
type Options struct {
	Repos *repo.Service
	Auth  auth.Provider
	// Logger defaults to slog.Default.
	Logger *slog.Logger
	// Version is shown to clients.
	Version string
	// Tracers and Meters receive spans and metrics. Without them, there are
	// none.
	Tracers trace.TracerProvider
	Meters  metric.MeterProvider
}

// service implements the services of the API.
type service struct {
	options Options
	measure *telemetry
}

// New returns the handler of the API. Its paths start at the root, so to serve it
// under a prefix, use http.StripPrefix.
func New(o Options) (http.Handler, error) {
	if o.Repos == nil || o.Auth == nil {
		return nil, errors.New("handler: Repos and Auth are required")
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.Tracers == nil {
		o.Tracers = tracenoop.NewTracerProvider()
	}
	if o.Meters == nil {
		o.Meters = metricnoop.NewMeterProvider()
	}
	measure, err := newTelemetry(o.Tracers, o.Meters)
	if err != nil {
		return nil, fmt.Errorf("handler: %w", err)
	}
	s := &service{options: o, measure: measure}
	handlerOptions := []connect.HandlerOption{
		connect.WithReadMaxBytes(maxMessageSize),
		connect.WithSendMaxBytes(maxMessageSize),
		connect.WithInterceptors(&interceptor{logger: o.Logger, measure: measure}),
	}
	mux := http.NewServeMux()
	mount := func(path string, h http.Handler) { mux.Handle(path, s.authenticate(h)) }
	mount(scmv1connect.NewServerServiceHandler(s, handlerOptions...))
	mount(scmv1connect.NewBlobServiceHandler(s, handlerOptions...))
	mount(scmv1connect.NewChangesetServiceHandler(s, handlerOptions...))
	mount(scmv1connect.NewFileServiceHandler(s, handlerOptions...))
	mount(scmv1connect.NewRefServiceHandler(s, handlerOptions...))
	mount(scmv1connect.NewImportServiceHandler(s, handlerOptions...))
	return mux, nil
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
func (s *service) authenticate(next http.Handler) http.Handler {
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
func (s *service) open(ctx context.Context, name string, need auth.Access) (*repo.Repo, repo.Person, error) {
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
	r, err := s.options.Repos.Repo(name)
	return r, repo.Person{Name: caller.Name, Email: caller.Email}, err
}
