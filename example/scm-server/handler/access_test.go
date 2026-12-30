package handler_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
	"github.com/behinddwalls/scm/api/scm/v1/scmv1connect"
	"github.com/behinddwalls/scm/example/scm-server/auth"
	"github.com/behinddwalls/scm/example/scm-server/handler"
	"github.com/behinddwalls/scm/example/scm-server/handler/handlertest"
	"github.com/behinddwalls/scm/server/extension/blobstore"
	"github.com/behinddwalls/scm/server/extension/refstore"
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

// needs has the access that each call needs, as docs/rfc/library.md lists it.
var needs = map[protoreflect.Name]auth.Access{
	"FindMissingBlobs": auth.Write,
	"UploadBlobs":      auth.Write,
	"UploadBlob":       auth.Write,
	"DownloadBlobs":    auth.Read,

	"CreateChangeset": auth.Write,
	"GetChangeset":    auth.Read,
	"ListHistory":     auth.Read,
	"ListFileHistory": auth.Read,

	"GetTrees":      auth.Read,
	"ListDirectory": auth.Read,
	"ReadFile":      auth.Read,

	"GetRef":    auth.Read,
	"ListRefs":  auth.Read,
	"CreateRef": auth.Write,
	"Land":      auth.Write,

	"FindImportedCommits": auth.Import,
	"ImportCommits":       auth.Import,
	"FinishImport":        auth.Import,
}

// tokenWith has a token of options for each access.
var tokenWith = map[auth.Access]string{auth.None: "nothing", auth.Read: "reader", auth.Write: "writer", auth.Import: "importer"}

// nonsense sets every field of a message to something that is refused when it is
// looked at.
func nonsense(msg protoreflect.Message) {
	value := func(field protoreflect.FieldDescriptor, empty protoreflect.Value) protoreflect.Value {
		switch field.Kind() {
		case protoreflect.StringKind:
			return protoreflect.ValueOfString("\x01 nonsense")
		case protoreflect.BytesKind:
			return protoreflect.ValueOfBytes([]byte("nonsense"))
		case protoreflect.BoolKind:
			return protoreflect.ValueOfBool(true)
		case protoreflect.EnumKind:
			return protoreflect.ValueOfEnum(99)
		case protoreflect.Int32Kind:
			return protoreflect.ValueOfInt32(-1)
		case protoreflect.Int64Kind:
			return protoreflect.ValueOfInt64(-1)
		case protoreflect.MessageKind:
			nonsense(empty.Message())
			return empty
		}
		panic("add a case for " + field.Kind().String())
	}
	fields := msg.Descriptor().Fields()
	for i := range fields.Len() {
		field := fields.Get(i)
		switch {
		case field.IsMap():
			key := protoreflect.ValueOfString("nonsense").MapKey()
			msg.Mutable(field).Map().Set(key, value(field.MapValue(), protoreflect.Value{}))
		case field.IsList():
			list := msg.Mutable(field).List()
			list.Append(value(field, list.NewElement()))
		default:
			msg.Set(field, value(field, msg.NewField(field)))
		}
	}
}

// TestEveryCallChecksAccess goes through all that scm.proto defines, because the
// controllers check nothing. Apart from the name of a repository, the requests are
// nonsense, so one that is looked at too early gives another error.
func TestEveryCallChecksAccess(t *testing.T) {
	o := options(t)
	url := handlertest.Start(t, o)
	o.Controller.Blobs = blobFactory(func(blobstore.Config) (blobstore.Store, error) {
		t.Error("files were opened before access was checked")
		return nil, errors.New("no files")
	})
	o.Controller.Refs = refFactory(func(refstore.Config) (refstore.Store, error) {
		t.Error("refs were opened before access was checked")
		return nil, errors.New("no refs")
	})
	urlWithoutStores := handlertest.Start(t, o)
	o.Handler.Auth = failingAuth{o.Handler.Auth}
	urlWithoutAccess := handlertest.Start(t, o)

	services := scmv1.File_scm_v1_scm_proto.Services()
	for i := range services.Len() {
		methods := services.Get(i).Methods()
		for j := range methods.Len() {
			method := methods.Get(j)
			t.Run(string(method.Name()), func(t *testing.T) {
				msg := dynamicpb.NewMessage(method.Input())
				nonsense(msg)
				repo := method.Input().Fields().ByName("repo")
				if repo != nil {
					msg.Set(repo, protoreflect.ValueOfString("demo"))
				}
				if err := call(t.Context(), urlWithoutStores, "", method, msg); connect.CodeOf(err) != connect.CodeUnauthenticated {
					t.Errorf("without a token: got %v, want UNAUTHENTICATED", err)
				}
				if method.Name() == "GetInfo" && repo == nil {
					return // the only call that anyone with a token may make
				}
				need := needs[method.Name()]
				if need == auth.None {
					t.Fatal("say in needs which access this call needs")
				}
				if err := call(t.Context(), urlWithoutStores, tokenWith[need-1], method, msg); connect.CodeOf(err) != connect.CodePermissionDenied {
					t.Errorf("with too little access: got %v, want PERMISSION_DENIED", err)
				}
				if err := call(t.Context(), url, tokenWith[need], method, msg); connect.CodeOf(err) == connect.CodePermissionDenied {
					t.Errorf("with just enough access: got %v", err)
				}
				if err := call(t.Context(), urlWithoutAccess, "importer", method, msg); connect.CodeOf(err) != connect.CodeUnavailable || strings.Contains(err.Error(), "10.0.0.1") {
					t.Errorf("when access can't be looked up: got %v, want UNAVAILABLE without details", err)
				}
			})
		}
	}
}

// TestNumberOfMessages checks that a client learns that it sent too few or too many
// messages, which isn't a fault of the server.
func TestNumberOfMessages(t *testing.T) {
	url := handlertest.Start(t, options(t))
	for _, n := range []int{0, 2} {
		c := connect.NewClient[scmv1.DownloadBlobsRequest, scmv1.DownloadBlobsResponse](
			&http.Client{Transport: bearer("reader")}, url+scmv1connect.BlobServiceDownloadBlobsProcedure)
		// Connect's client sends one message for this call. This makes it send any number.
		stream := c.CallClientStream(t.Context())
		for range n {
			if err := stream.Send(&scmv1.DownloadBlobsRequest{Repo: "demo"}); err != nil && !errors.Is(err, io.EOF) {
				t.Fatal(err)
			}
		}
		_, err := stream.CloseAndReceive()
		if connect.CodeOf(err) != connect.CodeUnimplemented || !strings.Contains(err.Error(), "exactly one message") {
			t.Errorf("with %d messages: got %v, want UNIMPLEMENTED with the reason", n, err)
		}
	}
}

// failingAuth can't look up what a caller may do.
type failingAuth struct{ handler.Auth }

func (failingAuth) Access(context.Context, auth.Identity, string) (auth.Access, error) {
	// The service that it asks may use the same kind of errors as this API.
	return auth.None, connect.NewError(connect.CodePermissionDenied, errors.New("dial 10.0.0.1: refused"))
}
