package handler

import (
	"cmp"
	"context"
	"io"

	"connectrpc.com/connect"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
	"github.com/behinddwalls/scm/example/scm-server/auth"
	"github.com/behinddwalls/scm/server/entity"
)

func (s *service) FindMissingBlobs(ctx context.Context, req *connect.Request[scmv1.FindMissingBlobsRequest]) (*connect.Response[scmv1.FindMissingBlobsResponse], error) {
	_, err := s.allow(ctx, req.Msg.Repo, auth.Write)
	if err != nil {
		return nil, err
	}
	ids, err := parseIDs(req.Msg.Ids)
	if err != nil {
		return nil, err
	}
	missing, err := s.options.Controllers.Blobs.FindMissing(ctx, req.Msg.Repo, ids)
	if err != nil {
		return nil, err
	}
	resp := &scmv1.FindMissingBlobsResponse{}
	for _, id := range missing {
		resp.MissingIds = append(resp.MissingIds, id.String())
	}
	return connect.NewResponse(resp), nil
}

func (s *service) UploadBlobs(ctx context.Context, req *connect.Request[scmv1.UploadBlobsRequest]) (*connect.Response[scmv1.UploadBlobsResponse], error) {
	_, err := s.allow(ctx, req.Msg.Repo, auth.Write)
	if err != nil {
		return nil, err
	}
	ids, err := s.options.Controllers.Blobs.PutAll(ctx, req.Msg.Repo, req.Msg.Contents)
	if err != nil {
		return nil, err
	}
	resp := &scmv1.UploadBlobsResponse{}
	for _, id := range ids {
		resp.Ids = append(resp.Ids, id.String())
	}
	return connect.NewResponse(resp), nil
}

func (s *service) UploadBlob(ctx context.Context, stream *connect.ClientStream[scmv1.UploadBlobRequest]) (*connect.Response[scmv1.UploadBlobResponse], error) {
	if !stream.Receive() {
		if err := stream.Err(); err != nil {
			return nil, err
		}
		return nil, entity.Invalidf("the upload has no messages")
	}
	first := stream.Msg()
	repo, size, data := first.Repo, first.Size, first.Data
	if _, err := s.allow(ctx, repo, auth.Write); err != nil {
		return nil, err
	}
	id, err := parseID(first.Id)
	if err != nil {
		return nil, err
	}
	if err := s.options.Controllers.Blobs.Put(ctx, repo, id, size, &uploadReader{stream: stream, data: data}); err != nil {
		return nil, err
	}
	return connect.NewResponse(&scmv1.UploadBlobResponse{}), nil
}

// uploadReader reads the content of an upload across its messages.
type uploadReader struct {
	stream *connect.ClientStream[scmv1.UploadBlobRequest]
	data   []byte
}

func (u *uploadReader) Read(p []byte) (int, error) {
	for len(u.data) == 0 {
		if !u.stream.Receive() {
			return 0, cmp.Or(u.stream.Err(), io.EOF)
		}
		u.data = u.stream.Msg().Data
	}
	n := copy(p, u.data)
	u.data = u.data[n:]
	return n, nil
}

func (s *service) DownloadBlobs(ctx context.Context, req *connect.Request[scmv1.DownloadBlobsRequest], stream *connect.ServerStream[scmv1.DownloadBlobsResponse]) error {
	_, err := s.allow(ctx, req.Msg.Repo, auth.Read)
	if err != nil {
		return err
	}
	ids, err := parseIDs(req.Msg.Ids)
	if err != nil {
		return err
	}
	for piece, err := range s.options.Controllers.Blobs.Read(ctx, req.Msg.Repo, ids) {
		if err != nil {
			return err
		}
		msg := &scmv1.DownloadBlobsResponse{Index: int32(piece.Index), Data: piece.Data, Last: piece.Last}
		if piece.First {
			msg.Size = piece.Size
		}
		if err := stream.Send(msg); err != nil {
			return err
		}
	}
	return nil
}

func (s *service) ReadFile(ctx context.Context, req *connect.Request[scmv1.ReadFileRequest], stream *connect.ServerStream[scmv1.ReadFileResponse]) error {
	_, err := s.allow(ctx, req.Msg.Repo, auth.Read)
	if err != nil {
		return err
	}
	for piece, err := range s.options.Controllers.Files.Read(ctx, req.Msg.Repo, req.Msg.Revision, req.Msg.Path) {
		if err != nil {
			return err
		}
		msg := &scmv1.ReadFileResponse{Data: piece.Data}
		if piece.First {
			msg.ChangesetId, msg.Mode, msg.BlobId, msg.Size = piece.Changeset.String(), scmv1.Mode(piece.Mode), piece.Blob.String(), piece.Size
		}
		if err := stream.Send(msg); err != nil {
			return err
		}
	}
	return nil
}
