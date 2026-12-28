package s3_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/behinddwalls/scm/extension/blobstore"
	"github.com/behinddwalls/scm/extension/blobstore/blobstoretest"
	"github.com/behinddwalls/scm/extension/blobstore/s3"
)

// urlVar names the server to test against, with the credentials in the URL,
// such as http://key:secret@localhost:8333. If it is unset, tests that need it
// fail in CI and are skipped elsewhere.
const urlVar = "SCM_TEST_S3_URL"

const bucket = "scm-test"

// partSize matches the constant of the same name in the package. A blob of at
// least this size is sent in parts.
const partSize = 8 << 20

func TestContract(t *testing.T) {
	client := connect(t)
	blobstoretest.Run(t, func(t *testing.T) blobstore.Store {
		return open(t, client, newPrefix())
	})
}

func TestLargeBlobs(t *testing.T) {
	client := connect(t)
	content := make([]byte, 2*partSize+1)
	rand.Read(content)
	for _, size := range []int{partSize - 1, partSize, partSize + 1, 2 * partSize, 2*partSize + 1} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			s := open(t, client, newPrefix())
			want := content[:size]
			if err := s.Put(t.Context(), "blob/a", bytes.NewReader(want)); err != nil {
				t.Fatal(err)
			}
			if got := get(t, s, "blob/a"); !bytes.Equal(got, want) {
				t.Errorf("got %d bytes that differ from the %d stored", len(got), len(want))
			}
			if info, err := s.Stat(t.Context(), "blob/a"); err != nil || info.Size != int64(size) {
				t.Errorf("Stat returned %v, %v", info, err)
			}
		})
	}
}

func TestFailedLargePutLeavesNothing(t *testing.T) {
	client := connect(t)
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
			s := open(t, client, prefix)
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

func TestPrefixesAreSeparate(t *testing.T) {
	client := connect(t)
	prefix := newPrefix()
	a, b := open(t, client, prefix+"/a"), open(t, client, prefix+"/b")
	if err := a.Put(t.Context(), "blob", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Stat(t.Context(), "blob"); !errors.Is(err, blobstore.ErrNotFound) {
		t.Errorf("Stat through another prefix returned %v, want ErrNotFound", err)
	}
	if got := get(t, open(t, client, prefix), "a/blob"); string(got) != "x" {
		t.Errorf("the object holds %q", got)
	}
}

// A wrong bucket is a mistake in the settings, not a missing blob.
func TestMissingBucket(t *testing.T) {
	s, err := s3.New(connect(t), bucket+"-missing", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(t.Context(), "blob"); err == nil || errors.Is(err, blobstore.ErrNotFound) {
		t.Errorf("Get returned %v", err)
	}
}

func TestNewRejects(t *testing.T) {
	client := awss3.New(awss3.Options{})
	for _, tt := range []struct{ bucket, prefix string }{
		{"", "v1/repo"},
		{bucket, "/v1"},
		{bucket, "v1/"},
		{bucket, "v1/../v2"},
	} {
		if _, err := s3.New(client, tt.bucket, tt.prefix); err == nil {
			t.Errorf("New accepted bucket %q with prefix %q", tt.bucket, tt.prefix)
		}
	}
}

func TestKeyTooLongWithPrefix(t *testing.T) {
	key := strings.Repeat("k/", 400) + "k"
	if err := blobstore.ValidateKey(key); err != nil {
		t.Fatal(err)
	}
	s := open(t, awss3.New(awss3.Options{}), strings.Repeat("p/", 120)+"p")
	if _, err := s.Stat(t.Context(), key); !errors.Is(err, blobstore.ErrInvalidKey) {
		t.Errorf("Stat returned %v, want ErrInvalidKey", err)
	}
}

// connect returns a client for the server under test, after making sure that
// the bucket exists.
func connect(t *testing.T) *awss3.Client {
	t.Helper()
	raw := os.Getenv(urlVar)
	if raw == "" {
		if os.Getenv("CI") != "" {
			t.Fatalf("%s must be set in CI", urlVar)
		}
		t.Skipf("%s is not set", urlVar)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("%s: %v", urlVar, err)
	}
	secret, _ := u.User.Password()
	client := awss3.New(awss3.Options{
		BaseEndpoint: aws.String(u.Scheme + "://" + u.Host),
		Region:       "us-east-1",
		Credentials:  credentials.NewStaticCredentialsProvider(u.User.Username(), secret, ""),
		UsePathStyle: true,
	})
	_, err = client.CreateBucket(t.Context(), &awss3.CreateBucketInput{Bucket: aws.String(bucket)})
	_, owned := errors.AsType[*types.BucketAlreadyOwnedByYou](err)
	_, exists := errors.AsType[*types.BucketAlreadyExists](err)
	if err != nil && !owned && !exists {
		t.Fatal(err)
	}
	return client
}

func open(t *testing.T, client *awss3.Client, prefix string) blobstore.Store {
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

func get(t *testing.T, s blobstore.Store, key string) []byte {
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
