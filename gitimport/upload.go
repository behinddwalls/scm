package gitimport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"

	"connectrpc.com/connect"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
	"github.com/behinddwalls/scm/api/scm/v1/scmv1connect"
)

const (
	// maxSmallBlob is the largest file the server takes together with others.
	// Files up to this size stay in memory between hashing and upload. Larger
	// ones are read from git a second time.
	maxSmallBlob = 1 << 20
	// maxPendingSize is how much waits in memory before it is uploaded.
	maxPendingSize = 16 << 20
	// maxGroupSize is about how much goes into one upload of small files.
	maxGroupSize = 4 << 20
	// maxPieceSize is how much of a large file goes into one message.
	maxPieceSize = 1 << 20
	// maxUploads is how many uploads run at once.
	maxUploads = 8
)

// uploader sends files to the server in batches, and only those it lacks.
type uploader struct {
	client scmv1connect.BlobServiceClient
	repo   string
	git    gitDir

	pending     []pendingBlob
	pendingSize int64
}

type pendingBlob struct {
	id      string
	size    int64
	git     string // the git blob's ID
	content []byte // only for blobs of up to maxSmallBlob bytes
}

// add queues a blob, which is on the server after the next flush.
func (u *uploader) add(ctx context.Context, p pendingBlob) error {
	u.pending = append(u.pending, p)
	u.pendingSize += int64(len(p.content))
	if len(u.pending) == maxItems || u.pendingSize > maxPendingSize {
		return u.flush(ctx)
	}
	return nil
}

// flush uploads the waiting blobs that the server does not have.
func (u *uploader) flush(ctx context.Context) error {
	if len(u.pending) == 0 {
		return nil
	}
	req := &scmv1.FindMissingBlobsRequest{Repo: u.repo}
	for _, p := range u.pending {
		req.Ids = append(req.Ids, p.id)
	}
	resp, err := u.client.FindMissingBlobs(ctx, connect.NewRequest(req))
	if err != nil {
		return fmt.Errorf("looking up files: %w", err)
	}
	missing := make(map[string]bool)
	for _, id := range resp.Msg.MissingIds {
		missing[id] = true
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var wg sync.WaitGroup
	slots := make(chan struct{}, maxUploads)
	start := func(send func() error) {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			if ctx.Err() != nil {
				return
			}
			if err := send(); err != nil {
				cancel(err)
			}
		})
	}
	var small [][]byte
	var smallSize int64
	sendSmall := func() {
		if len(small) > 0 {
			contents := small
			start(func() error { return u.putSmall(ctx, contents) })
			small, smallSize = nil, 0
		}
	}
	for _, p := range u.pending {
		switch {
		case !missing[p.id]:
		case p.size > maxSmallBlob:
			start(func() error { return u.putLarge(ctx, p) })
		default:
			small = append(small, p.content)
			if smallSize += p.size; smallSize > maxGroupSize {
				sendSmall()
			}
		}
	}
	sendSmall()
	wg.Wait()
	u.pending, u.pendingSize = nil, 0
	return context.Cause(ctx)
}

func (u *uploader) putSmall(ctx context.Context, contents [][]byte) error {
	req := &scmv1.UploadBlobsRequest{Repo: u.repo, Contents: contents}
	if _, err := u.client.UploadBlobs(ctx, connect.NewRequest(req)); err != nil {
		return fmt.Errorf("uploading files: %w", err)
	}
	return nil
}

// putLarge streams a blob from git, so that it is never in memory as a whole.
func (u *uploader) putLarge(ctx context.Context, p pendingBlob) (err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("uploading git blob %s: %w", p.git, err)
		}
	}()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel() // abandons the upload if git fails

	r, err := u.git.open(ctx, p.git)
	if err != nil {
		return err
	}
	defer r.Close()
	stream := u.client.UploadBlob(ctx)
	msg := &scmv1.UploadBlobRequest{Repo: u.repo, Id: p.id, Size: p.size}
	buf := make([]byte, maxPieceSize)
	for {
		n, readErr := io.ReadFull(r, buf)
		if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
			return readErr
		}
		msg.Data = buf[:n]
		// If the server has stopped listening, CloseAndReceive says why.
		if err := stream.Send(msg); err != nil && !errors.Is(err, io.EOF) {
			return err
		} else if err != nil || readErr != nil {
			break
		}
		msg = &scmv1.UploadBlobRequest{}
	}
	_, err = stream.CloseAndReceive()
	return err
}
