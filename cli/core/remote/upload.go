package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"

	"connectrpc.com/connect"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
	"github.com/behinddwalls/scm/platform/base/object"
)

const (
	maxIDs     = 1000    // per request, set by the API
	smallBlob  = 1 << 20 // the largest that may share a request, set by the API
	batchBytes = 4 << 20 // of small blobs in one request
	maxUploads = 8       // requests at once
)

// ErrChanged means that a file no longer had the content it was announced
// with.
var ErrChanged = errors.New("the file changed while it was being uploaded")

// Blob is file content that a server may need.
type Blob struct {
	ID   object.ID
	Size int64
	// Name is used in error messages.
	Name string
	// Open may be called from several goroutines at once.
	Open func() (io.ReadCloser, error)
}

// Upload sends the blobs that the server does not have. It opens only those,
// several at a time.
func (c *Client) Upload(ctx context.Context, repo string, blobs []Blob) error {
	missing, err := c.missing(ctx, repo, blobs)
	if err != nil {
		return err
	}
	if err := c.checkSizes(ctx, missing); err != nil {
		return err
	}
	return inParallel(ctx, maxUploads, batches(missing), func(ctx context.Context, batch []Blob) error {
		if len(batch) == 1 && batch[0].Size > smallBlob {
			return c.uploadLarge(ctx, repo, batch[0])
		}
		return c.uploadSmall(ctx, repo, batch)
	})
}

// batches groups small blobs into requests. Each large one is on its own.
func batches(blobs []Blob) [][]Blob {
	var all [][]Blob
	var batch []Blob
	var size int64
	for _, b := range blobs {
		if b.Size > smallBlob {
			all = append(all, []Blob{b})
			continue
		}
		if len(batch) > 0 && (size+b.Size > batchBytes || len(batch) == maxIDs) {
			all = append(all, batch)
			batch, size = nil, 0
		}
		batch = append(batch, b)
		size += b.Size
	}
	if len(batch) > 0 {
		all = append(all, batch)
	}
	return all
}

// missing returns the blobs that the server lacks, each once.
func (c *Client) missing(ctx context.Context, repo string, blobs []Blob) ([]Blob, error) {
	byID := make(map[string]Blob, len(blobs))
	var ids []string
	for _, b := range blobs {
		id := b.ID.String()
		if _, ok := byID[id]; !ok {
			byID[id] = b
			ids = append(ids, id)
		}
	}
	var missing []Blob
	for chunk := range slices.Chunk(ids, maxIDs) {
		resp, err := c.Blobs.FindMissingBlobs(ctx, connect.NewRequest(&scmv1.FindMissingBlobsRequest{Repo: repo, Ids: chunk}))
		if err != nil {
			return nil, err
		}
		for _, id := range resp.Msg.MissingIds {
			b, ok := byID[id]
			if !ok {
				return nil, fmt.Errorf("the server asked for %q, which was not offered", id)
			}
			missing = append(missing, b)
		}
	}
	return missing, nil
}

// checkSizes names a file that is too large before anything is sent. The
// server would refuse it too, but only after the upload.
func (c *Client) checkSizes(ctx context.Context, blobs []Blob) error {
	largest := Blob{}
	for _, b := range blobs {
		if b.Size > largest.Size {
			largest = b
		}
	}
	if largest.Size <= smallBlob {
		return nil
	}
	info, err := c.GetInfo(ctx)
	if err != nil {
		return err
	}
	if largest.Size > info.MaxBlobSize {
		return fmt.Errorf("%s has %d bytes, and this server accepts at most %d", largest.Name, largest.Size, info.MaxBlobSize)
	}
	return nil
}

func (c *Client) uploadSmall(ctx context.Context, repo string, blobs []Blob) error {
	req := &scmv1.UploadBlobsRequest{Repo: repo}
	for _, b := range blobs {
		content, err := readBlob(b)
		if err != nil {
			return fmt.Errorf("upload %s: %w", b.Name, err)
		}
		req.Contents = append(req.Contents, content)
	}
	_, err := c.Blobs.UploadBlobs(ctx, connect.NewRequest(req))
	return err
}

// readBlob reads a small blob and makes sure it is the one that was announced.
func readBlob(b Blob) ([]byte, error) {
	r, err := b.Open()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	content, err := io.ReadAll(io.LimitReader(r, b.Size+1))
	if err != nil {
		return nil, err
	}
	if object.Sum(object.KindBlob, content) != b.ID {
		return nil, ErrChanged
	}
	return content, nil
}

// uploadLarge streams a blob, so that it is never in memory as a whole.
func (c *Client) uploadLarge(ctx context.Context, repo string, b Blob) (err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("upload %s: %w", b.Name, err)
		}
	}()
	r, err := b.Open()
	if err != nil {
		return err
	}
	defer r.Close()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel() // gives up the upload if reading fails
	stream := c.Blobs.UploadBlob(ctx)
	hasher := object.NewHasher(object.KindBlob)
	// One byte more than expected is enough to notice that the file grew.
	content := io.TeeReader(io.LimitReader(r, b.Size+1), hasher)
	req := &scmv1.UploadBlobRequest{Repo: repo, Id: b.ID.String(), Size: b.Size}
	buf := make([]byte, smallBlob)
	for {
		n, err := io.ReadFull(content, buf)
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			return err
		}
		req.Data = buf[:n]
		if sendErr := stream.Send(req); sendErr != nil {
			break // CloseAndReceive has the reason
		}
		if err != nil {
			break
		}
		req = &scmv1.UploadBlobRequest{}
	}
	if _, err := stream.CloseAndReceive(); err != nil {
		if connect.CodeOf(err) == connect.CodeInvalidArgument && hasher.ID() != b.ID {
			return ErrChanged
		}
		return err
	}
	return nil
}
