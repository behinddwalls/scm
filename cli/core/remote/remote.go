// Package remote talks to an scm server. It adds to the generated API client
// what every command needs: the token, batching, and checking what arrives.
package remote

import (
	"context"
	"net/http"

	"connectrpc.com/connect"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
	"github.com/behinddwalls/scm/api/scm/v1/scmv1connect"
)

// Client is a connection to one server as one user.
type Client struct {
	Server     scmv1connect.ServerServiceClient
	Blobs      scmv1connect.BlobServiceClient
	Changesets scmv1connect.ChangesetServiceClient
	Files      scmv1connect.FileServiceClient
	Refs       scmv1connect.RefServiceClient
	Import     scmv1connect.ImportServiceClient
}

// New returns a Client. It does not contact the server yet.
func New(httpClient *http.Client, serverURL, token string) *Client {
	auth := connect.WithInterceptors(bearer(token))
	return &Client{
		Server:     scmv1connect.NewServerServiceClient(httpClient, serverURL, auth),
		Blobs:      scmv1connect.NewBlobServiceClient(httpClient, serverURL, auth),
		Changesets: scmv1connect.NewChangesetServiceClient(httpClient, serverURL, auth),
		Files:      scmv1connect.NewFileServiceClient(httpClient, serverURL, auth),
		Refs:       scmv1connect.NewRefServiceClient(httpClient, serverURL, auth),
		Import:     scmv1connect.NewImportServiceClient(httpClient, serverURL, auth),
	}
}

// GetInfo checks the address and token.
func (c *Client) GetInfo(ctx context.Context) (*scmv1.GetInfoResponse, error) {
	resp, err := c.Server.GetInfo(ctx, connect.NewRequest(&scmv1.GetInfoRequest{}))
	if err != nil {
		return nil, err
	}
	return resp.Msg, nil
}

// bearer adds the token to every call.
type bearer string

func (b bearer) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		req.Header().Set("Authorization", "Bearer "+string(b))
		return next(ctx, req)
	}
}

func (b bearer) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return func(ctx context.Context, spec connect.Spec) connect.StreamingClientConn {
		conn := next(ctx, spec)
		conn.RequestHeader().Set("Authorization", "Bearer "+string(b))
		return conn
	}
}

func (b bearer) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return next
}
