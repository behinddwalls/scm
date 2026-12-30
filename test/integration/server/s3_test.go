package server_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/behinddwalls/scm/server/extension/blobstore"
	"github.com/behinddwalls/scm/server/extension/blobstore/blobstoretest"
	"github.com/behinddwalls/scm/server/extension/blobstore/s3"
	"github.com/behinddwalls/scm/test/testutil/testservers"
)

// partSize matches the constant of the same name in package s3. A blob of at
// least this size is sent in parts.
const partSize = 8 << 20

func TestS3Contract(t *testing.T) {
	client, bucket := startS3(t)
	blobstoretest.Run(t, func(t *testing.T) blobstore.Store {
		return openS3(t, client, bucket, newPrefix())
	})
}

func TestS3LargeBlobs(t *testing.T) {
	client, bucket := startS3(t)
	content := make([]byte, 2*partSize+1)
	rand.Read(content)
	for _, size := range []int{partSize - 1, partSize, partSize + 1, 2 * partSize, 2*partSize + 1} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			s := openS3(t, client, bucket, newPrefix())
			want := content[:size]
			if err := s.Put(t.Context(), "blob/a", bytes.NewReader(want)); err != nil {
				t.Fatal(err)
			}
			if got := readBlob(t, s, "blob/a"); !bytes.Equal(got, want) {
				t.Errorf("got %d bytes that differ from the %d stored", len(got), len(want))
			}
			if info, err := s.Stat(t.Context(), "blob/a"); err != nil || info.Size != int64(size) {
				t.Errorf("Stat returned %v, %v", info, err)
			}
		})
	}
}

func TestS3FailedLargePutLeavesNothing(t *testing.T) {
	client, bucket := startS3(t)
	broken := errors.New("connection lost")
	tests := []struct {
		name string
		body func(cancel func()) io.Reader
		want error
	}{
		{"FailedRead", func(func()) io.Reader {
			return io.MultiReader(zeros(2*partSize), readerFunc(func([]byte) (int, error) { return 0, broken }))
		}, broken},
		{"Cancelled", func(cancel func()) io.Reader {
			return io.MultiReader(zeros(2*partSize), readerFunc(func(p []byte) (int, error) {
				cancel()
				return copy(p, "x"), io.EOF
			}))
		}, context.Canceled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prefix := newPrefix()
			s := openS3(t, client, bucket, prefix)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if err := s.Put(ctx, "blob/a", tt.body(cancel)); !errors.Is(err, tt.want) {
				t.Errorf("Put returned %v, want %v", err, tt.want)
			}
			if _, err := s.Stat(t.Context(), "blob/a"); !errors.Is(err, blobstore.ErrNotFound) {
				t.Errorf("Stat returned %v, want ErrNotFound", err)
			}
			uploads, err := client.ListMultipartUploads(t.Context(), &awss3.ListMultipartUploadsInput{
				Bucket: aws.String(bucket),
				Prefix: aws.String(prefix),
			})
			if err != nil {
				t.Fatal(err)
			}
			if n := len(uploads.Uploads); n != 0 {
				t.Errorf("%d unfinished uploads left behind", n)
			}
		})
	}
}

func TestS3PrefixesAreSeparate(t *testing.T) {
	client, bucket := startS3(t)
	prefix := newPrefix()
	a, b := openS3(t, client, bucket, prefix+"/a"), openS3(t, client, bucket, prefix+"/b")
	if err := a.Put(t.Context(), "blob", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Stat(t.Context(), "blob"); !errors.Is(err, blobstore.ErrNotFound) {
		t.Errorf("Stat through another prefix returned %v, want ErrNotFound", err)
	}
	if got := readBlob(t, openS3(t, client, bucket, prefix), "a/blob"); string(got) != "x" {
		t.Errorf("the object holds %q", got)
	}
}

// A wrong bucket is a mistake in the settings, not a missing blob.
func TestS3MissingBucket(t *testing.T) {
	client, bucket := startS3(t)
	s, err := s3.New(client, bucket+"-missing", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(t.Context(), "blob"); err == nil || errors.Is(err, blobstore.ErrNotFound) {
		t.Errorf("Get returned %v", err)
	}
}

// startS3 returns a client for the server under test, and a bucket on it.
func startS3(t *testing.T) (*awss3.Client, string) {
	t.Helper()
	server := testservers.StartS3(t)
	return server.Client(), server.Bucket
}

func openS3(t *testing.T, client *awss3.Client, bucket, prefix string) blobstore.Store {
	t.Helper()
	s, err := s3.New(client, bucket, prefix)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// newPrefix returns a prefix that no other test or run uses, which is how a
// test gets an empty store.
func newPrefix() string { return strings.ToLower(rand.Text()) }

func readBlob(t *testing.T, s blobstore.Store, key string) []byte {
	t.Helper()
	r, err := s.Get(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func zeros(n int64) io.Reader {
	return io.LimitReader(readerFunc(func(p []byte) (int, error) {
		clear(p)
		return len(p), nil
	}), n)
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }
