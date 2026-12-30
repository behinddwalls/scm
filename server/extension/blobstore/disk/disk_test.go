package disk_test

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/behinddwalls/scm/server/extension/blobstore"
	"github.com/behinddwalls/scm/server/extension/blobstore/blobstoretest"
	"github.com/behinddwalls/scm/server/extension/blobstore/disk"
)

func TestContract(t *testing.T) {
	blobstoretest.Run(t, func(t *testing.T) blobstore.Store {
		return open(t, t.TempDir())
	})
}

func TestReopen(t *testing.T) {
	root := filepath.Join(t.TempDir(), "new", "store")
	if err := open(t, root).Put(t.Context(), "blob/a", strings.NewReader("kept")); err != nil {
		t.Fatal(err)
	}
	r, err := open(t, root).Get(t.Context(), "blob/a")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if got, err := io.ReadAll(r); err != nil || string(got) != "kept" {
		t.Errorf("got %q, %v", got, err)
	}
}

// TestReadingCreatesNothing checks that asking for a store that nobody has
// written to leaves no trace.
func TestReadingCreatesNothing(t *testing.T) {
	root := filepath.Join(t.TempDir(), "store")
	if _, err := open(t, root).Stat(t.Context(), "blob/a"); !errors.Is(err, blobstore.ErrNotFound) {
		t.Errorf("Stat returned %v, want ErrNotFound", err)
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the directory exists: %v", err)
	}
}

func TestFailedPutLeavesNoFiles(t *testing.T) {
	root := t.TempDir()
	if err := open(t, root).Put(t.Context(), "blob/a", iotest.ErrReader(io.ErrUnexpectedEOF)); err == nil {
		t.Fatal("Put succeeded")
	}
	left, err := os.ReadDir(filepath.Join(root, ".tmp"))
	if err != nil || len(left) != 0 {
		t.Errorf("temporary files left behind: %v, %v", left, err)
	}
}

func open(t *testing.T, root string) blobstore.Store {
	t.Helper()
	s, err := disk.New(root)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
