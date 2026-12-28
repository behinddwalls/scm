package server

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"connectrpc.com/connect"

	"github.com/behinddwalls/scm/extension/auth"
	"github.com/behinddwalls/scm/internal/repo"
	"github.com/behinddwalls/scm/object"
)

// codes says how each kind of error reaches the client.
var codes = []struct {
	err  error
	code connect.Code
}{
	{auth.ErrUnauthenticated, connect.CodeUnauthenticated},
	{repo.ErrInvalid, connect.CodeInvalidArgument},
	{object.ErrInvalid, connect.CodeInvalidArgument},
	{repo.ErrNotFound, connect.CodeNotFound},
	{repo.ErrAlreadyExists, connect.CodeAlreadyExists},
	{repo.ErrContention, connect.CodeAborted},
	{context.Canceled, connect.CodeCanceled},
	{context.DeadlineExceeded, connect.CodeDeadlineExceeded},
}

// toConnectError gives an error its code. An error of no known kind comes from
// storage or from a bug. Its text may hold addresses or keys, so it goes to the
// log and the client gets a general one.
func toConnectError(ctx context.Context, logger *slog.Logger, err error) error {
	var known *connect.Error
	if err == nil || errors.As(err, &known) {
		return err
	}
	for _, c := range codes {
		if errors.Is(err, c.err) {
			return connect.NewError(c.code, err)
		}
	}
	logger.ErrorContext(ctx, "request failed", "error", err)
	return connect.NewError(connect.CodeUnavailable, errors.New("the server could not do this now, and its log says why"))
}

// interceptor turns errors into the API's codes, and logs every call.
type interceptor struct{ logger *slog.Logger }

func (i *interceptor) finish(ctx context.Context, procedure string, start time.Time, err error) error {
	err = toConnectError(ctx, i.logger, err)
	code := "ok"
	if err != nil {
		code = connect.CodeOf(err).String()
	}
	i.logger.InfoContext(ctx, "call", "procedure", procedure, "caller", callerOf(ctx).Name, "code", code, "duration", time.Since(start))
	return err
}

func (i *interceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		start := time.Now()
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
		return i.finish(ctx, conn.Spec().Procedure, start, next(ctx, conn))
	}
}

func (i *interceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}
