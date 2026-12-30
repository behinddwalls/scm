package handler

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"time"

	"connectrpc.com/connect"
	"go.opentelemetry.io/otel/trace"

	"github.com/behinddwalls/scm/example/scm-server/auth"
	"github.com/behinddwalls/scm/server/entity"
)

// answer is an error whose code and text are meant for the client. Only this package
// makes them. Any other connect.Error is not taken as one, because a store or an Auth
// may return that of another service that it calls.
type answer struct{ err *connect.Error }

func (a *answer) Error() string { return a.err.Error() }
func (a *answer) Unwrap() error { return a.err }

// clientConn is a connection whose errors are answers. They say what went wrong with
// it, such as a message over the limit.
type clientConn struct {
	connect.StreamingHandlerConn
	received int // messages
}

// Receive also refuses a request that should be one message and isn't. Connect does
// that too, but with an error that looks like one from anywhere else.
func (c *clientConn) Receive(msg any) error {
	err := c.StreamingHandlerConn.Receive(msg)
	if err == nil {
		c.received++
	}
	one := c.Spec().StreamType == connect.StreamTypeServer
	if one && (c.received > 1 || c.received == 0 && errors.Is(err, io.EOF)) {
		return &answer{connect.NewError(connect.CodeUnimplemented, errors.New("this call takes exactly one message"))}
	}
	return asAnswer(err)
}

func (c *clientConn) Send(msg any) error { return asAnswer(c.StreamingHandlerConn.Send(msg)) }

func asAnswer(err error) error {
	if e, ok := errors.AsType[*connect.Error](err); ok {
		return &answer{e}
	}
	return err
}

// requestCodes has a code for every error that entity.IsRequestError accepts. Their
// text is meant for the client.
var requestCodes = []struct {
	err  error
	code connect.Code
}{
	{entity.ErrInvalid, connect.CodeInvalidArgument},
	{entity.ErrNotFound, connect.CodeNotFound},
	{entity.ErrAlreadyExists, connect.CodeAlreadyExists},
}

// toConnectError returns what to tell the client about an error. Any error that
// is not about the request may come from storage and hold addresses or keys, so
// the client gets a fixed text. The caller must log the original.
func toConnectError(ctx context.Context, err error) *connect.Error {
	if known, ok := errors.AsType[*answer](err); ok {
		return known.err
	}
	for _, r := range requestCodes {
		if errors.Is(err, r.err) {
			return connect.NewError(r.code, err)
		}
	}
	code, text := connect.CodeUnavailable, "the server could not do this now, and its log says why"
	switch {
	case errors.Is(err, auth.ErrUnauthenticated):
		code, text = connect.CodeUnauthenticated, "the access token is missing or not valid"
	case errors.Is(err, entity.ErrContention):
		code, text = connect.CodeAborted, "others kept landing on this branch first, so try again"
	case errors.Is(err, entity.ErrUnknownFormat):
		code, text = connect.CodeUnimplemented, "this server is too old for this repository"
	case errors.Is(err, entity.ErrBehind):
		code, text = connect.CodeInternal, "the server's database needs recovery, so nothing was changed"
	case errors.Is(err, entity.ErrDamaged):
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
		return i.finish(ctx, conn.Spec().Procedure, start, next(ctx, &clientConn{StreamingHandlerConn: conn}))
	}
}

func (i *interceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}
