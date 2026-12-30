// Package handler serves the scm API over HTTP. For each call, it finds out who is
// calling and whether they may do that, has a controller do it, and turns the result
// into the API's messages and errors. It logs and measures every call.
//
// The controllers check no access, so every call here that names a repository starts
// with allow.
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
	"github.com/behinddwalls/scm/example/scm-server/auth"
	"github.com/behinddwalls/scm/server/controller"
	"github.com/behinddwalls/scm/server/entity"
)

const maxMessageSize = 64 << 20

// Auth decides who callers are and what they may do. The one of this server is
// auth.Tokens. An error other than auth.ErrUnauthenticated means that it could not
// decide. The call is then refused, and the client is told to try again.
type Auth interface {
	// Authenticate returns who a token belongs to, or auth.ErrUnauthenticated.
	Authenticate(ctx context.Context, token string) (auth.Identity, error)
	// Access returns what a caller may do in a repository, which need not exist.
	Access(ctx context.Context, caller auth.Identity, repo string) (auth.Access, error)
}

// Options are what the API needs from the program that serves it.
type Options struct {
	Controllers *controller.Controllers
	Auth        Auth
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
	if o.Controllers == nil || o.Auth == nil {
		return nil, errors.New("handler: Controllers and Auth are required")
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
	repo   string // set by allow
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

// allow returns who is calling if they have at least the given access to a
// repository, and otherwise an error.
func (s *service) allow(ctx context.Context, repo string, need auth.Access) (entity.Person, error) {
	if err := entity.ValidateRepoName(repo); err != nil {
		return entity.Person{}, err
	}
	c := callOf(ctx)
	c.repo = repo
	have, err := s.options.Auth.Access(ctx, c.caller, repo)
	if err != nil {
		return entity.Person{}, fmt.Errorf("look up access: %w", err)
	}
	if have < need {
		return entity.Person{}, &answer{connect.NewError(connect.CodePermissionDenied,
			fmt.Errorf("%s may not do this in repository %s", c.caller.Name, repo))}
	}
	return entity.Person{Name: c.caller.Name, Email: c.caller.Email}, nil
}
