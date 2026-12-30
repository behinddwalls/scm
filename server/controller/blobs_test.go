package controller_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/behinddwalls/scm/platform/base/object"
	"github.com/behinddwalls/scm/server/entity"
	"github.com/behinddwalls/scm/server/extension/blobstore"
	"github.com/behinddwalls/scm/test/testutil/testrepo"
	"github.com/behinddwalls/scm/test/testutil/teststores"
)

func TestBlobs(t *testing.T) {
	r := testrepo.New(t)
	random := make([]byte, 3<<20)
	for i := range random {
		random[i] = byte(rand.Int())
	}
	put := func(id object.ID, size int64, content []byte) error {
		return r.Blobs.Put(t.Context(), testrepo.Name, id, size, bytes.NewReader(content))
	}
	for _, content := range [][]byte{{}, []byte("x"), random, bytes.Repeat([]byte("abc"), 2<<20)} {
		id := object.Sum(object.KindBlob, content)
		size := int64(len(content))
		if missing, err := r.Blobs.FindMissing(t.Context(), testrepo.Name, []object.ID{id}); err != nil || len(missing) != 1 {
			t.Errorf("before: missing %v, %v", missing, err)
		}
		for name, err := range map[string]error{
			"wrong ID":  put(object.Sum(object.KindBlob, []byte("other")), size, content),
			"too long":  put(id, size-1, content),
			"too short": put(id, size+1, content),
		} {
			if !errors.Is(err, entity.ErrInvalid) {
				t.Errorf("%s: got %v, want ErrInvalid", name, err)
			}
		}
		if err := put(id, size, content); err != nil {
			t.Fatal(err)
		}
		// Storing it again the other way must leave it readable.
		if ids, err := r.Blobs.PutAll(t.Context(), testrepo.Name, [][]byte{content}); err != nil || ids[0] != id {
			t.Fatalf("PutAll returned %v, %v", ids, err)
		}
		if missing, err := r.Blobs.FindMissing(t.Context(), testrepo.Name, []object.ID{id}); err != nil || len(missing) != 0 {
			t.Errorf("after: missing %v, %v", missing, err)
		}
		if got, err := r.Read(id); err != nil || !bytes.Equal(got, content) {
			t.Errorf("read back %d bytes of %d: %v", len(got), size, err)
		}
	}
	if err := put(object.ID{}, r.MaxBlobSize()+1, nil); !errors.Is(err, entity.ErrInvalid) {
		t.Errorf("a file over the limit gave %v, want ErrInvalid", err)
	}
	if _, err := r.Blobs.PutAll(t.Context(), testrepo.Name, [][]byte{make([]byte, r.MaxBlobSize()+1)}); !errors.Is(err, entity.ErrInvalid) {
		t.Errorf("a small upload over the limit gave %v, want ErrInvalid", err)
	}
	if _, err := r.Blobs.FindMissing(t.Context(), testrepo.Name, make([]object.ID, 1001)); !errors.Is(err, entity.ErrInvalid) {
		t.Errorf("too many IDs gave %v, want ErrInvalid", err)
	}
}

// TestReadPieces checks how blobs are cut into pieces, and that a caller can stop at
// any of them.
func TestReadPieces(t *testing.T) {
	r := testrepo.New(t)
	large := bytes.Repeat([]byte("abcdefg"), 200_000) // over the 1 MiB that is read ahead
	ids, err := r.Blobs.PutAll(t.Context(), testrepo.Name, [][]byte{[]byte("x"), large, {}})
	if err != nil {
		t.Fatal(err)
	}
	var pieces []entity.BlobPiece
	content := make([][]byte, len(ids))
	for piece, err := range r.Blobs.Read(t.Context(), testrepo.Name, ids) {
		if err != nil {
			t.Fatal(err)
		}
		first := len(content[piece.Index]) == 0
		content[piece.Index] = append(content[piece.Index], piece.Data...)
		if last := len(content[piece.Index]) == int(piece.Size); piece.First != first || piece.Last != last {
			t.Errorf("piece %d of blob %d has First %v and Last %v", len(pieces), piece.Index, piece.First, piece.Last)
		}
		pieces = append(pieces, piece)
	}
	if string(content[0]) != "x" || !bytes.Equal(content[1], large) || len(content[2]) != 0 {
		t.Error("the blobs differ from what was stored")
	}
	if len(pieces) != 8 || pieces[7].Index != 2 {
		t.Errorf("got %d pieces, want 6 of the large blob and one of each other", len(pieces))
	}
	for stop := 1; stop <= len(pieces); stop++ {
		n := 0
		for _, err := range r.Blobs.Read(t.Context(), testrepo.Name, ids) {
			if err != nil {
				t.Fatal(err)
			}
			if n++; n == stop {
				break
			}
		}
	}
	// What comes before a blob that is missing arrives.
	n := 0
	for _, err = range r.Blobs.Read(t.Context(), testrepo.Name, []object.ID{ids[0], object.Sum(object.KindBlob, []byte("nothing")), ids[2]}) {
		n++
	}
	if n != 2 || !errors.Is(err, entity.ErrNotFound) {
		t.Errorf("with a missing blob, got %d results, the last with %v, want ErrNotFound after one", n, err)
	}
}

// TestPutReturnsReadersError checks that a caller can tell a failure of its own reader
// from one of the store.
func TestPutReturnsReadersError(t *testing.T) {
	r := testrepo.New(t)
	gone := errors.New("the client is gone")
	content := io.MultiReader(strings.NewReader("abc"), iotest.ErrReader(gone))
	if err := r.Blobs.Put(t.Context(), testrepo.Name, object.Sum(object.KindBlob, []byte("abcdef")), 6, content); err != gone {
		t.Errorf("got %v, want the very error of the reader", err)
	}
}

// brokenPut fails when told to, in the middle of a file, and then takes time to clean up.
type brokenPut struct {
	blobstore.Store
	fail chan struct{}
}

var errDown = errors.New("the store is down")

func (b brokenPut) Put(_ context.Context, _ string, r io.Reader) error {
	go io.Copy(io.Discard, r)
	<-b.fail
	time.Sleep(2 * time.Second)
	return errDown
}

// TestPutReturnsStoresError has a store that fails while the caller's reader waits, as
// for a slow client. If that reader fails too before Put returns, the store is still the
// reason.
func TestPutReturnsStoresError(t *testing.T) {
	blobs, refs := teststores.New(t)
	fail := make(chan struct{})
	r := testrepo.Open(t, blobs.Wrap(func(s blobstore.Store) blobstore.Store { return brokenPut{s, fail} }), refs)
	synctest.Test(t, func(t *testing.T) {
		content := readerFunc(func([]byte) (int, error) {
			close(fail)
			time.Sleep(time.Second)
			return 0, errors.New("the client is gone")
		})
		if err := r.Blobs.Put(t.Context(), testrepo.Name, object.Sum(object.KindBlob, []byte("abcdef")), 6, content); !errors.Is(err, errDown) {
			t.Errorf("got %v, want the error of the store", err)
		}
	})
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }
