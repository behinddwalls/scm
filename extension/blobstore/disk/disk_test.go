package disk_test

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/behinddwalls/scm/extension/blobstore"
	"github.com/behinddwalls/scm/extension/blobstore/blobstoretest"
	"github.com/behinddwalls/scm/extension/blobstore/disk"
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
