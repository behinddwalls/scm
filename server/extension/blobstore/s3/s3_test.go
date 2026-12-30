package s3_test

import (
	"errors"
	"strings"
	"testing"

	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/behinddwalls/scm/server/extension/blobstore"
	"github.com/behinddwalls/scm/server/extension/blobstore/s3"
)

func TestNewRejects(t *testing.T) {
	client := awss3.New(awss3.Options{})
	for _, tt := range []struct{ bucket, prefix string }{
		{"", "v1/repo"},
		{"bucket", "/v1"},
		{"bucket", "v1/"},
		{"bucket", "v1/../v2"},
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
	s, err := s3.New(awss3.New(awss3.Options{}), "bucket", strings.Repeat("p/", 120)+"p")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Stat(t.Context(), key); !errors.Is(err, blobstore.ErrInvalidKey) {
		t.Errorf("Stat returned %v, want ErrInvalidKey", err)
	}
}
