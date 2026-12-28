package server

import (
	"context"
	"io"

	"connectrpc.com/connect"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
	"github.com/behinddwalls/scm/extension/auth"
	"github.com/behinddwalls/scm/internal/repo"
	"github.com/behinddwalls/scm/object"
)

const (
	pieceSize = 256 << 10 // how much content one message of a stream carries
	// smallBlob is the largest blob that DownloadBlobs reads ahead, and
	// readAhead how many. Together they bound the memory of one call.
	smallBlob = 1 << 20
	readAhead = 32
)

func (s *Server) FindMissingBlobs(ctx context.Context, req *connect.Request[scmv1.FindMissingBlobsRequest]) (*connect.Response[scmv1.FindMissingBlobsResponse], error) {
	r, _, err := s.open(ctx, req.Msg.Repo, auth.Write)
	if err != nil {
		return nil, err
	}
	ids, err := parseIDs(req.Msg.Ids)
	if err != nil {
		return nil, err
	}
	missing, err := r.MissingBlobs(ctx, ids)
	if err != nil {
		return nil, err
	}
	resp := &scmv1.FindMissingBlobsResponse{}
	for _, id := range missing {
		resp.MissingIds = append(resp.MissingIds, id.String())
	}
	return connect.NewResponse(resp), nil
}

func (s *Server) UploadBlobs(ctx context.Context, req *connect.Request[scmv1.UploadBlobsRequest]) (*connect.Response[scmv1.UploadBlobsResponse], error) {
	r, _, err := s.open(ctx, req.Msg.Repo, auth.Write)
	if err != nil {
		return nil, err
	}
	ids, err := r.PutBlobs(ctx, req.Msg.Contents)
	if err != nil {
		return nil, err
	}
	resp := &scmv1.UploadBlobsResponse{}
	for _, id := range ids {
		resp.Ids = append(resp.Ids, id.String())
	}
	return connect.NewResponse(resp), nil
}

func (s *Server) UploadBlob(ctx context.Context, stream *connect.ClientStream[scmv1.UploadBlobRequest]) (*connect.Response[scmv1.UploadBlobResponse], error) {
	if !stream.Receive() {
		if err := stream.Err(); err != nil {
			return nil, err
		}
		return nil, invalidf("the upload has no messages")
	}
	first := stream.Msg()
	r, _, err := s.open(ctx, first.Repo, auth.Write)
	if err != nil {
		return nil, err
	}
	id, err := object.ParseID(first.Id)
	if err != nil {
		return nil, err
	}
	if err := r.PutBlob(ctx, id, first.Size, &uploadReader{stream: stream, data: first.Data}); err != nil {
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
			if err := u.stream.Err(); err != nil {
				return 0, err
			}
			return 0, io.EOF
		}
		u.data = u.stream.Msg().Data
	}
	n := copy(p, u.data)
	u.data = u.data[n:]
	return n, nil
}

// download is a blob on its way to a client. A small one is already in memory.
type download struct {
	size    int64
	content []byte // unless it is large
	err     error
}

// startDownload reads a small blob. It only looks up the size of a large one,
// because a store may drop a connection that waits for its turn.
func startDownload(ctx context.Context, r *repo.Repo, id object.ID) download {
	size, rc, err := r.OpenBlob(ctx, id)
	if err != nil {
		return download{err: err}
	}
	defer rc.Close()
	if size > smallBlob {
		return download{size: size}
	}
	content, err := io.ReadAll(rc)
	return download{size: size, content: content, err: err}
}

func (s *Server) DownloadBlobs(ctx context.Context, req *connect.Request[scmv1.DownloadBlobsRequest], stream *connect.ServerStream[scmv1.DownloadBlobsResponse]) error {
	r, _, err := s.open(ctx, req.Msg.Repo, auth.Read)
	if err != nil {
		return err
	}
	ids, err := parseIDs(req.Msg.Ids)
	if err != nil {
		return err
	}

	// Blobs are read a few ahead of the one being sent, so that many small ones
	// do not each wait for the store.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	queue := make(chan chan download, readAhead)
	go func() {
		defer close(queue)
		for _, id := range ids {
			next := make(chan download, 1)
			select {
			case queue <- next:
			case <-ctx.Done():
				return
			}
			go func() { next <- startDownload(ctx, r, id) }()
		}
	}()
	for i, id := range ids {
		next, ok := <-queue
		if !ok {
			return ctx.Err()
		}
		if err := sendDownload(ctx, stream, r, int32(i), id, <-next); err != nil {
			return err
		}
	}
	return nil
}

func sendDownload(ctx context.Context, stream *connect.ServerStream[scmv1.DownloadBlobsResponse], r *repo.Repo, index int32, id object.ID, d download) error {
	if d.err != nil {
		return d.err
	}
	if d.size <= smallBlob {
		return stream.Send(&scmv1.DownloadBlobsResponse{Index: index, Size: d.size, Data: d.content, Last: true})
	}
	size, content, err := r.OpenBlob(ctx, id)
	if err != nil {
		return err
	}
	defer content.Close()
	return sendPieces(content, size, func(piece []byte, first, last bool) error {
		msg := &scmv1.DownloadBlobsResponse{Index: index, Data: piece, Last: last}
		if first {
			msg.Size = size
		}
		return stream.Send(msg)
	})
}

func (s *Server) ReadFile(ctx context.Context, req *connect.Request[scmv1.ReadFileRequest], stream *connect.ServerStream[scmv1.ReadFileResponse]) error {
	r, _, err := s.open(ctx, req.Msg.Repo, auth.Read)
	if err != nil {
		return err
	}
	id, c, err := r.Resolve(ctx, req.Msg.Revision)
	if err != nil {
		return err
	}
	entry, err := r.Lookup(ctx, c, req.Msg.Path)
	if err != nil {
		return err
	}
	if entry.Mode == object.ModeDir {
		return invalidf("%q is a directory", req.Msg.Path)
	}
	size, content, err := r.OpenBlob(ctx, entry.ID)
	if err != nil {
		return err
	}
	defer content.Close()
	return sendPieces(content, size, func(piece []byte, first, _ bool) error {
		msg := &scmv1.ReadFileResponse{Data: piece}
		if first {
			msg.ChangesetId, msg.Mode, msg.BlobId, msg.Size = id.String(), scmv1.Mode(entry.Mode), entry.ID.String(), size
		}
		return stream.Send(msg)
	})
}

// sendPieces sends content of a known size in pieces, at least one. The last is
// sent only after the content has proved to be undamaged.
func sendPieces(content io.Reader, size int64, send func(piece []byte, first, last bool) error) error {
	buf := make([]byte, pieceSize)
	for first := true; ; first = false {
		piece := buf[:min(size, pieceSize)]
		if _, err := io.ReadFull(content, piece); err != nil {
			return err
		}
		size -= int64(len(piece))
		if size == 0 {
			// Reading to the end is what checks the content.
			if _, err := io.Copy(io.Discard, content); err != nil {
				return err
			}
		}
		if err := send(piece, first, size == 0); err != nil || size == 0 {
			return err
		}
	}
}
