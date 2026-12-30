// Package release tests the archives that people download to get scm.
package release

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"debug/elf"
	"debug/macho"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/behinddwalls/scm/internal/testtools"
)

// Where Bazel put the archives, with a space between them. BUILD.bazel sets it.
var archivePaths string

// platforms says which machine the program in each archive has to be for.
var platforms = map[string]struct {
	goos, goarch string
	cpu          any
}{
	"scm_Darwin_arm64.tar.gz":  {"darwin", "arm64", macho.CpuArm64},
	"scm_Darwin_x86_64.tar.gz": {"darwin", "amd64", macho.CpuAmd64},
	"scm_Linux_aarch64.tar.gz": {"linux", "arm64", elf.EM_AARCH64},
	"scm_Linux_x86_64.tar.gz":  {"linux", "amd64", elf.EM_X86_64},
}

func TestArchives(t *testing.T) {
	paths := strings.Fields(archivePaths)
	if len(paths) == 0 {
		testtools.Find(t, "") // fails if Bazel runs this
		t.Skip("run this test with ./bazel test")
	}
	if len(paths) != len(platforms) {
		t.Errorf("there are %d archives, want %d", len(paths), len(platforms))
	}
	for _, path := range paths {
		name := filepath.Base(path)
		t.Run(name, func(t *testing.T) {
			platform, ok := platforms[name]
			if !ok {
				t.Fatal("this test doesn't know the archive")
			}
			files := unpack(t, testtools.Find(t, path))
			if len(files["LICENSE"].data) == 0 {
				t.Error("the licence is missing")
			}
			if !bytes.Contains(files["THIRD_PARTY_LICENSES"].data, []byte("github.com/spf13/cobra")) {
				t.Error("the licences of the libraries inside scm are missing")
			}
			scm := files["scm"]
			if scm.mode != 0o755 {
				t.Errorf("scm has mode %o, want 755", scm.mode)
			}
			if got := cpu(t, platform.goos, scm.data); got != platform.cpu {
				t.Errorf("scm is for %v, want %v", got, platform.cpu)
			}
			if platform.goos == runtime.GOOS && platform.goarch == runtime.GOARCH {
				run(t, scm.data)
			}
		})
	}
}

type file struct {
	mode int64
	data []byte
}

func unpack(t *testing.T, path string) map[string]file {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	unzipped, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]file{}
	for r := tar.NewReader(unzipped); ; {
		header, err := r.Next()
		if errors.Is(err, io.EOF) {
			return files
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		files[header.Name] = file{header.Mode, data}
	}
}

// cpu returns the kind of processor that a program is for.
func cpu(t *testing.T, goos string, program []byte) any {
	t.Helper()
	if goos == "darwin" {
		f, err := macho.NewFile(bytes.NewReader(program))
		if err != nil {
			t.Fatal(err)
		}
		return f.Cpu
	}
	f, err := elf.NewFile(bytes.NewReader(program))
	if err != nil {
		t.Fatal(err)
	}
	return f.Machine
}

// run checks that the program starts.
func run(t *testing.T, program []byte) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "scm")
	if err := os.WriteFile(path, program, 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(path, "--version").CombinedOutput()
	if err != nil {
		t.Fatalf("scm --version: %v\n%s", err, out)
	}
	if !strings.HasPrefix(string(out), "scm version ") {
		t.Errorf("scm --version printed %q", out)
	}
}
