package handler_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
	"github.com/behinddwalls/scm/example/scm-server/auth"
	"github.com/behinddwalls/scm/example/scm-server/handler"
	"github.com/behinddwalls/scm/example/scm-server/handler/handlertest"
)

// call sends a message to any procedure of the API, and returns the error that it
// answers with.
func call(ctx context.Context, url, token string, method protoreflect.MethodDescriptor, msg *dynamicpb.Message) error {
	procedure := fmt.Sprintf("/%s/%s", method.Parent().FullName(), method.Name())
	c := connect.NewClient[dynamicpb.Message, dynamicpb.Message](&http.Client{Transport: bearer(token)}, url+procedure,
		connect.WithSchema(method),
		connect.WithResponseInitializer(func(_ connect.Spec, msg any) error {
			*msg.(*dynamicpb.Message) = *dynamicpb.NewMessage(method.Output())
			return nil
		}))
	switch {
	case method.IsStreamingClient():
		stream := c.CallClientStream(ctx)
		stream.Send(msg) // if it fails, the answer has the reason
		_, err := stream.CloseAndReceive()
		return err
	case method.IsStreamingServer():
		stream, err := c.CallServerStream(ctx, connect.NewRequest(msg))
		if err != nil {
			return err
		}
		defer stream.Close()
		for stream.Receive() {
		}
		return stream.Err()
	}
	_, err := c.CallUnary(ctx, connect.NewRequest(msg))
	return err
}

// TestEveryCallChecksAccess goes through all that scm.proto defines, because the
// controllers check nothing. The requests name a repository and are otherwise empty,
// so one that is looked at too early gives another error.
func TestEveryCallChecksAccess(t *testing.T) {
	o := options(t)
	url := handlertest.Start(t, o)
	o.Handler.Auth = failingAuth{o.Handler.Auth}
	urlWithoutAccess := handlertest.Start(t, o)

	unnamed := 0
	services := scmv1.File_scm_v1_scm_proto.Services()
	for i := range services.Len() {
		methods := services.Get(i).Methods()
		for j := range methods.Len() {
			method := methods.Get(j)
			t.Run(string(method.Name()), func(t *testing.T) {
				msg := dynamicpb.NewMessage(method.Input())
				repo := method.Input().Fields().ByName("repo")
				if repo != nil {
					msg.Set(repo, protoreflect.ValueOfString("demo"))
				}
				if err := call(t.Context(), url, "", method, msg); connect.CodeOf(err) != connect.CodeUnauthenticated {
					t.Errorf("without a token: got %v, want UNAUTHENTICATED", err)
				}
				if repo == nil {
					unnamed++
					return
				}
				if err := call(t.Context(), url, "nothing", method, msg); connect.CodeOf(err) != connect.CodePermissionDenied {
					t.Errorf("with a token that may do nothing: got %v, want PERMISSION_DENIED", err)
				}
				if err := call(t.Context(), urlWithoutAccess, "importer", method, msg); connect.CodeOf(err) != connect.CodeUnavailable || strings.Contains(err.Error(), "10.0.0.1") {
					t.Errorf("when access can't be looked up: got %v, want UNAVAILABLE without details", err)
				}
			})
		}
	}
	if unnamed != 1 {
		t.Errorf("%d calls name no repository, want only GetInfo", unnamed)
	}
}

// failingAuth can't look up what a caller may do.
type failingAuth struct{ handler.Auth }

func (failingAuth) Access(context.Context, auth.Identity, string) (auth.Access, error) {
	// The service that it asks may use the same kind of errors as this API.
	return auth.None, connect.NewError(connect.CodePermissionDenied, errors.New("dial 10.0.0.1: refused"))
}
