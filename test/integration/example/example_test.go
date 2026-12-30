// Package example_test runs the example server, as it is built, on a real Postgres and
// a real S3 server.
package example_test

import (
	"bytes"
	"net"
	"net/http"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"connectrpc.com/connect"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
	"github.com/behinddwalls/scm/cli/core/remote"
	"github.com/behinddwalls/scm/test/testutil"
	"github.com/behinddwalls/scm/test/testutil/testservers"
)

// serverPath is where Bazel put the server. BUILD.bazel sets it.
var serverPath string

func TestMain(m *testing.M) { testservers.Main(m) }

// TestServeWithServices lands a change on one run of the server, and reads it on the
// next.
func TestServeWithServices(t *testing.T) {
	s3 := testservers.StartS3(t)
	s := &server{t: t, program: testutil.Find(t, serverPath), address: freeAddress(t)}
	s.env = append(os.Environ(),
		"SCM_LISTEN="+s.address, "SCM_ADMIN_TOKEN=admin-token", "SCM_ADMIN_NAME=Ada",
		"SCM_REFSTORE=postgres", "SCM_POSTGRES_URL="+testservers.StartPostgres(t),
		"SCM_BLOBSTORE=s3", "SCM_S3_ENDPOINT="+s3.Endpoint, "SCM_S3_BUCKET="+s3.Bucket, "SCM_S3_PATH_STYLE=true",
		"AWS_ACCESS_KEY_ID="+s3.AccessKey, "AWS_SECRET_ACCESS_KEY="+s3.SecretKey)
	if out, err := s.command("migrate").CombinedOutput(); err != nil {
		t.Fatalf("migrate: %v\n%s", err, out)
	}
	c := remote.New(http.DefaultClient, "http://"+s.address, "admin-token")

	var head string
	s.running(func() {
		uploaded, err := c.Blobs.UploadBlobs(t.Context(), connect.NewRequest(&scmv1.UploadBlobsRequest{Repo: "demo", Contents: [][]byte{[]byte("hello")}}))
		if err != nil {
			t.Fatal(err)
		}
		create := func(base, path string) string {
			created, err := c.Changesets.CreateChangeset(t.Context(), connect.NewRequest(&scmv1.CreateChangesetRequest{
				Repo: "demo", BaseId: base, Changes: []*scmv1.Change{{Path: path, Mode: scmv1.Mode_MODE_FILE, BlobId: uploaded.Msg.Ids[0]}},
			}))
			if err != nil {
				t.Fatal(err)
			}
			return created.Msg.Changeset.Id
		}
		first := create("", "a")
		if _, err := c.Refs.CreateRef(t.Context(), connect.NewRequest(&scmv1.CreateRefRequest{Repo: "demo", Name: "main", ChangesetId: first})); err != nil {
			t.Fatal(err)
		}
		landed, err := c.Refs.Land(t.Context(), connect.NewRequest(&scmv1.LandRequest{Repo: "demo", Ref: "main", ChangesetId: create(first, "b"), RequestId: "one"}))
		if err != nil || landed.Msg.GetLanded() == nil {
			t.Fatalf("Land returned %v, %v", landed, err)
		}
		head = landed.Msg.GetLanded().ChangesetId
	})
	s.running(func() {
		dir, err := c.Files.ListDirectory(t.Context(), connect.NewRequest(&scmv1.ListDirectoryRequest{Repo: "demo", Revision: "main"}))
		if err != nil || dir.Msg.ChangesetId != head || len(dir.Msg.Tree.Entries) != 2 {
			t.Errorf("ListDirectory returned %v, %v, want 2 files at %s", dir, err, head)
		}
	})
}

type server struct {
	t       *testing.T
	program string
	address string
	env     []string
}

func (s *server) command(args ...string) *exec.Cmd {
	cmd := exec.CommandContext(s.t.Context(), s.program, args...)
	cmd.Env = s.env
	return cmd
}

// running runs the server while do runs, and then stops it as Docker does.
func (s *server) running(do func()) {
	s.t.Helper()
	var log bytes.Buffer
	cmd := s.command()
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	stopped := make(chan error, 1)
	go func() { stopped <- cmd.Wait() }()
	for start := time.Now(); s.command("healthcheck").Run() != nil; time.Sleep(20 * time.Millisecond) {
		select {
		case err := <-stopped:
			s.t.Fatalf("the server stopped: %v\n%s", err, &log)
		default:
		}
		if time.Since(start) > 20*time.Second {
			s.t.Fatal("the server did not get ready")
		}
	}
	do()
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		s.t.Fatal(err)
	}
	if err := <-stopped; err != nil {
		s.t.Errorf("the server stopped with %v\n%s", err, &log)
	}
}

func freeAddress(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}
