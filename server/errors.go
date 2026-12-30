package server

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"connectrpc.com/connect"
	"go.opentelemetry.io/otel/trace"

	"github.com/behinddwalls/scm/extension/auth"
	"github.com/behinddwalls/scm/internal/repo"
	"github.com/behinddwalls/scm/object"
)

// requestErrors are the kinds of errors that say what is wrong with a request.
// Their text is meant for the client.
var requestErrors = []struct {
	err  error
	code connect.Code
}{
	{repo.ErrInvalid, connect.CodeInvalidArgument},
	{object.ErrInvalid, connect.CodeInvalidArgument},
	{repo.ErrNotFound, connect.CodeNotFound},
	{repo.ErrAlreadyExists, connect.CodeAlreadyExists},
}

// toConnectError returns what to tell the client about an error. Any error that
// is not about the request may come from storage and hold addresses or keys, so
// the client gets a fixed text. The caller must log the original.
func toConnectError(ctx context.Context, err error) *connect.Error {
	var known *connect.Error
	if errors.As(err, &known) {
		return known
	}
	for _, r := range requestErrors {
		if errors.Is(err, r.err) {
			return connect.NewError(r.code, err)
		}
	}
	code, text := connect.CodeUnavailable, "the server could not do this now, and its log says why"
	switch {
	case errors.Is(err, auth.ErrUnauthenticated):
		code, text = connect.CodeUnauthenticated, "the access token is missing or not valid"
	case errors.Is(err, repo.ErrContention):
		code, text = connect.CodeAborted, "others kept landing on this branch first, so try again"
	case errors.Is(err, repo.ErrUnknownFormat):
		code, text = connect.CodeUnimplemented, "this server is too old for this repository"
	case errors.Is(err, repo.ErrBehind):
		code, text = connect.CodeInternal, "the server's database needs recovery, so nothing was changed"
	case errors.Is(err, repo.ErrDamaged):
		code, text = connect.CodeDataLoss, "the server has damaged data"
	// Only the request's own context counts. A store can also give up on
	// something by itself, and that is the server's problem.
	case errors.Is(ctx.Err(), context.Canceled):
		code, text = connect.CodeCanceled, "the request was canceled"
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		code, text = connect.CodeDeadlineExceeded, "the request took longer than its time limit"
	}
	return connect.NewError(code, errors.New(text))
}

// interceptor turns errors into the API's codes, and logs and measures every
// call.
type interceptor struct {
	logger  *slog.Logger
	measure *telemetry
}

func (i *interceptor) finish(ctx context.Context, procedure string, start time.Time, err error) error {
	c := callOf(ctx)
	took := time.Since(start)
	attrs := []any{"procedure", procedure, "caller", c.caller.Name, "repo", c.repo, "duration", took}
	if span := trace.SpanContextFromContext(ctx); span.HasTraceID() {
		attrs = append(attrs, "trace", span.TraceID().String())
	}
	if err == nil {
		i.measure.endCall(ctx, procedure, c.repo, took, nil)
		i.logger.InfoContext(ctx, "call", append(attrs, "code", "ok")...)
		return nil
	}
	told := toConnectError(ctx, err)
	i.measure.endCall(ctx, procedure, c.repo, took, told)
	level := slog.LevelInfo
	if slices.Contains(serverFaults, told.Code()) {
		level = slog.LevelError
	}
	i.logger.Log(ctx, level, "call", append(attrs, "code", told.Code().String(), "error", err)...)
	return told
}

func (i *interceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		start := time.Now()
		ctx, _ = i.measure.startCall(ctx, req.Header(), req.Spec().Procedure)
		resp, err := next(ctx, req)
		if err = i.finish(ctx, req.Spec().Procedure, start, err); err != nil {
			return nil, err
		}
		return resp, nil
	}
}

func (i *interceptor) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return func(ctx context.Context, conn connect.StreamingHandlerConn) error {
		start := time.Now()
		ctx, _ = i.measure.startCall(ctx, conn.RequestHeader(), conn.Spec().Procedure)
		return i.finish(ctx, conn.Spec().Procedure, start, next(ctx, conn))
	}
}

func (i *interceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}
