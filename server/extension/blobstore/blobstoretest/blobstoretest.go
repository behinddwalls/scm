// Package blobstoretest holds the tests that every blobstore.Store must pass.
package blobstoretest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"testing/iotest"

	"github.com/behinddwalls/scm/server/extension/blobstore"
)

// Run tests a Store. It calls open for each test, which must return a Store
// that holds nothing and clean up through t.Cleanup.
func Run(t *testing.T, open func(t *testing.T) blobstore.Store) {
	tests := []struct {
		name string
		run  func(t *testing.T, s blobstore.Store)
	}{
		{"RoundTrip", testRoundTrip},
		{"Missing", testMissing},
		{"PutTwice", testPutTwice},
		{"PutDifferent", testPutDifferent},
		{"FailedRead", testFailedRead},
		{"CancelledContext", testCancelledContext},
		{"InvalidKey", testInvalidKey},
		{"ConcurrentPuts", testConcurrentPuts},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { tt.run(t, open(t)) })
	}
}

const key = "blob/ab/sha256-ab12"

func testRoundTrip(t *testing.T, s blobstore.Store) {
	longest := "reflog/" + strings.Repeat("n", 255) + "/1"
	large := bytes.Repeat([]byte("0123456789abcdef"), 512<<10) // 8 MiB
	contents := map[string][]byte{
		"empty":                {},
		"blob/ab/small":        []byte("hello\x00\r\n\xff"),
		"blob/ab/large":        large,
		"reflog/git%2fmain/01": []byte("entry"),
		"a_b.c-d":              []byte("punctuation"),
		longest:                []byte("long name"),
	}
	for k, want := range contents {
		mustPut(t, s, k, want)
	}
	for k, want := range contents {
		expect(t, s, k, want)
	}
}

func testMissing(t *testing.T, s blobstore.Store) {
	expectMissing(t, s, key)
	mustPut(t, s, key, []byte("x"))
	expectMissing(t, s, key+"0")
	expectMissing(t, s, "blob/ab") // only a parent of a stored key
}

func testPutTwice(t *testing.T, s blobstore.Store) {
	for range 2 {
		mustPut(t, s, key, []byte("same"))
		expect(t, s, key, []byte("same"))
	}
}

// testPutDifferent writes two versions of one blob, as happens when a server
// starts to compress differently. Either may be kept, but never a mix.
func testPutDifferent(t *testing.T, s blobstore.Store) {
	first, second := bytes.Repeat([]byte("1"), 100<<10), bytes.Repeat([]byte("2"), 90<<10)
	mustPut(t, s, key, first)
	mustPut(t, s, key, second)
	got, err := read(t, s, key)
	if err != nil || !bytes.Equal(got, first) && !bytes.Equal(got, second) {
		t.Errorf("Get returned %d bytes, %v, want either version whole", len(got), err)
	}
}

func testFailedRead(t *testing.T, s blobstore.Store) {
	broken := errors.New("connection lost")
	r := io.MultiReader(strings.NewReader("hel"), iotest.ErrReader(broken))
	if err := s.Put(t.Context(), key, r); !errors.Is(err, broken) {
		t.Errorf("Put returned %v, want the reader's error", err)
	}
	expectMissing(t, s, key)
	// A failed Put must not get in the way of a later one.
	mustPut(t, s, key, []byte("hello"))
}

func testCancelledContext(t *testing.T, s blobstore.Store) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.Put(ctx, key, strings.NewReader("hello")); !errors.Is(err, context.Canceled) {
		t.Errorf("Put returned %v, want context.Canceled", err)
	}
	expectMissing(t, s, key)
}

func testInvalidKey(t *testing.T, s blobstore.Store) {
	for _, k := range []string{"", "/a", "a/", "a//b", "../a", "a/../b", ".tmp/a", "A", "a b", `a\b`, "é", strings.Repeat("a", 256), strings.Repeat("a/", 500) + "a"} {
		if err := s.Put(t.Context(), k, strings.NewReader("x")); !errors.Is(err, blobstore.ErrInvalidKey) {
			t.Errorf("Put(%.20q) returned %v, want ErrInvalidKey", k, err)
		}
		if r, err := s.Get(t.Context(), k); !errors.Is(err, blobstore.ErrInvalidKey) {
			t.Errorf("Get(%.20q) returned %v, want ErrInvalidKey", k, err)
			if err == nil {
				r.Close()
			}
		}
		if _, err := s.Stat(t.Context(), k); !errors.Is(err, blobstore.ErrInvalidKey) {
			t.Errorf("Stat(%.20q) returned %v, want ErrInvalidKey", k, err)
		}
	}
}

// testConcurrentPuts writes the same few keys from many goroutines while
// others read them. Each writer has a version of its own. A reader may find
// nothing or any whole version, but never part of one or a mix.
func testConcurrentPuts(t *testing.T, s blobstore.Store) {
	const keys, workers = 4, 8
	content := func(worker int) []byte { return bytes.Repeat([]byte{byte('a' + worker)}, 256<<10-worker) }
	name := func(k int) string { return fmt.Sprintf("blob/%02d/shared", k) }
	check := func(got []byte) {
		if len(got) == 0 || !bytes.Equal(got, content(int(got[0]-'a'))) {
			t.Errorf("Get returned a partial or mixed blob of %d bytes", len(got))
		}
	}

	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for k := range keys {
				if err := s.Put(t.Context(), name(k), bytes.NewReader(content(w))); err != nil {
					t.Errorf("Put: %v", err)
				}
			}
		})
		wg.Go(func() {
			for k := range keys {
				got, err := read(t, s, name(k))
				if errors.Is(err, blobstore.ErrNotFound) {
					continue
				}
				if err != nil {
					t.Errorf("Get: %v", err)
				} else {
					check(got)
				}
			}
		})
	}
	wg.Wait()
	for k := range keys {
		got, err := read(t, s, name(k))
		if err != nil {
			t.Errorf("Get: %v", err)
		} else {
			check(got)
		}
	}
}

func mustPut(t *testing.T, s blobstore.Store, key string, content []byte) {
	t.Helper()
	if err := s.Put(t.Context(), key, bytes.NewReader(content)); err != nil {
		t.Fatalf("Put(%q): %v", key, err)
	}
}

func read(t *testing.T, s blobstore.Store, key string) ([]byte, error) {
	r, err := s.Get(t.Context(), key)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}

func expect(t *testing.T, s blobstore.Store, key string, want []byte) {
	t.Helper()
	got, err := read(t, s, key)
	if err != nil {
		t.Errorf("Get(%q): %v", key, err)
	} else if !bytes.Equal(got, want) {
		t.Errorf("Get(%q) returned %d bytes that differ from the %d stored", key, len(got), len(want))
	}
	info, err := s.Stat(t.Context(), key)
	if err != nil {
		t.Errorf("Stat(%q): %v", key, err)
	} else if info.Size != int64(len(want)) {
		t.Errorf("Stat(%q) returned size %d, want %d", key, info.Size, len(want))
	}
}

func expectMissing(t *testing.T, s blobstore.Store, key string) {
	t.Helper()
	if r, err := s.Get(t.Context(), key); !errors.Is(err, blobstore.ErrNotFound) {
		t.Errorf("Get(%q) returned %v, want ErrNotFound", key, err)
		if err == nil {
			r.Close()
		}
	}
	if _, err := s.Stat(t.Context(), key); !errors.Is(err, blobstore.ErrNotFound) {
		t.Errorf("Stat(%q) returned %v, want ErrNotFound", key, err)
	}
}
