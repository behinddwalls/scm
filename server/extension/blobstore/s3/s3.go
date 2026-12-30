// Package s3 stores blobs as objects in a bucket on Amazon S3 or a server that
// speaks the same protocol.
//
// The store needs permission to list the bucket as well as to read and write
// objects. Without it, S3 reports a missing object as access denied, which the
// store cannot tell apart from a real refusal.
//
// A server that stops during a large Put leaves an unfinished multipart upload
// behind. It is never visible as a blob, but it takes up space, so give the
// bucket a lifecycle rule that aborts incomplete multipart uploads.
package s3

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/behinddwalls/scm/server/extension/blobstore"
)

const (
	// A blob smaller than partSize is sent in one request, and a larger one in
	// parts of that size. Only one part is held in memory at a time. S3 allows
	// 10,000 parts, which limits a blob to 78 GiB.
	partSize = 8 << 20

	maxObjectKeyLen = 1024 // a limit set by S3
	abortTimeout    = 10 * time.Second
)

type store struct {
	client *awss3.Client
	bucket string
	prefix string
}

// New returns a Store that keeps its objects in bucket, under prefix and a
// slash. The prefix follows the rules of blobstore.ValidateKey and may be empty.
// The bucket must already exist.
//
// The client decides the endpoint, the credentials, the retries and whether
// checksums are sent.
func New(client *awss3.Client, bucket, prefix string) (blobstore.Store, error) {
	if bucket == "" {
		return nil, errors.New("s3 blob store: no bucket given")
	}
	if prefix != "" {
		if err := blobstore.ValidateKey(prefix); err != nil {
			return nil, fmt.Errorf("s3 blob store: prefix: %w", err)
		}
		prefix += "/"
	}
	return &store{client: client, bucket: bucket, prefix: prefix}, nil
}

func (s *store) objectKey(key string) (*string, error) {
	if err := blobstore.ValidateKey(key); err != nil {
		return nil, err
	}
	key = s.prefix + key
	if len(key) > maxObjectKeyLen {
		return nil, fmt.Errorf("%w: longer than %d bytes with its prefix", blobstore.ErrInvalidKey, maxObjectKeyLen)
	}
	return &key, nil
}

func (s *store) Put(ctx context.Context, key string, r io.Reader) error {
	objectKey, err := s.objectKey(key)
	if err != nil {
		return err
	}
	if err := s.put(ctx, objectKey, r); err != nil {
		return fmt.Errorf("put %s: %w", key, err)
	}
	return nil
}

func (s *store) put(ctx context.Context, objectKey *string, r io.Reader) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Content is held in memory because the client has to read it again to retry.
	var part bytes.Buffer
	last, err := readPart(&part, r)
	if err != nil {
		return err
	}
	if !last {
		return s.putParts(ctx, objectKey, &part, r)
	}
	_, err = s.client.PutObject(ctx, &awss3.PutObjectInput{
		Bucket: &s.bucket,
		Key:    objectKey,
		Body:   bytes.NewReader(part.Bytes()),
	})
	return err
}

// readPart fills part from r, and reports whether r has ended. When r ends
// exactly where a part does, only the next call notices, and leaves part empty.
func readPart(part *bytes.Buffer, r io.Reader) (last bool, err error) {
	part.Reset()
	_, err = io.CopyN(part, r, partSize)
	if err == io.EOF {
		return true, nil
	}
	return false, err
}

// putParts sends a large blob, whose first part has been read already, as a
// multipart upload. It becomes visible only when the upload is completed.
func (s *store) putParts(ctx context.Context, objectKey *string, part *bytes.Buffer, r io.Reader) (err error) {
	// S3 has to be told at the start which checksum the parts will carry.
	var algorithm types.ChecksumAlgorithm
	if s.client.Options().RequestChecksumCalculation != aws.RequestChecksumCalculationWhenRequired {
		algorithm = types.ChecksumAlgorithmCrc32
	}
	upload, err := s.client.CreateMultipartUpload(ctx, &awss3.CreateMultipartUploadInput{
		Bucket:            &s.bucket,
		Key:               objectKey,
		ChecksumAlgorithm: algorithm,
	})
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			s.abort(ctx, objectKey, upload.UploadId)
		}
	}()

	var parts []types.CompletedPart
	for last := false; part.Len() > 0; {
		number := aws.Int32(int32(len(parts) + 1))
		sent, err := s.client.UploadPart(ctx, &awss3.UploadPartInput{
			Bucket:            &s.bucket,
			Key:               objectKey,
			UploadId:          upload.UploadId,
			PartNumber:        number,
			Body:              bytes.NewReader(part.Bytes()),
			ChecksumAlgorithm: algorithm,
		})
		if err != nil {
			return err
		}
		parts = append(parts, types.CompletedPart{
			PartNumber:    number,
			ETag:          sent.ETag,
			ChecksumCRC32: sent.ChecksumCRC32,
		})
		if last {
			break
		}
		if last, err = readPart(part, r); err != nil {
			return err
		}
	}
	_, err = s.client.CompleteMultipartUpload(ctx, &awss3.CompleteMultipartUploadInput{
		Bucket:          &s.bucket,
		Key:             objectKey,
		UploadId:        upload.UploadId,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: parts},
	})
	return err
}

// abort frees the parts of a failed upload. It is only cleaning up, so it
// also runs when ctx has ended, and its own failure is not reported.
func (s *store) abort(ctx context.Context, objectKey, uploadID *string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), abortTimeout)
	defer cancel()
	s.client.AbortMultipartUpload(ctx, &awss3.AbortMultipartUploadInput{
		Bucket:   &s.bucket,
		Key:      objectKey,
		UploadId: uploadID,
	})
}

func (s *store) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	objectKey, err := s.objectKey(key)
	if err != nil {
		return nil, err
	}
	out, err := s.client.GetObject(ctx, &awss3.GetObjectInput{Bucket: &s.bucket, Key: objectKey})
	if err != nil {
		if _, ok := errors.AsType[*types.NoSuchKey](err); ok {
			err = blobstore.ErrNotFound
		}
		return nil, fmt.Errorf("get %s: %w", key, err)
	}
	return out.Body, nil
}

func (s *store) Stat(ctx context.Context, key string) (blobstore.Info, error) {
	objectKey, err := s.objectKey(key)
	if err != nil {
		return blobstore.Info{}, err
	}
	out, err := s.client.HeadObject(ctx, &awss3.HeadObjectInput{Bucket: &s.bucket, Key: objectKey})
	if err != nil {
		// The reply to a HEAD request has no body, so a missing bucket looks the
		// same as a missing object here.
		if _, ok := errors.AsType[*types.NotFound](err); ok {
			err = blobstore.ErrNotFound
		}
		return blobstore.Info{}, fmt.Errorf("stat %s: %w", key, err)
	}
	return blobstore.Info{Size: aws.ToInt64(out.ContentLength)}, nil
}
