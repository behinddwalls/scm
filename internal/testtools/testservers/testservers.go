// Package testservers starts the servers that tests need: Postgres, and one with
// the API of Amazon S3. Under "go test", which doesn't have them, a test that
// asks for one is skipped.
package testservers

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/jackc/pgx/v5"

	"github.com/behinddwalls/scm/internal/testtools"
)

// Where Bazel put the programs. BUILD.bazel sets these.
var postgresPath, weedPath string

// S3 is a server with the API of Amazon S3.
type S3 struct {
	Endpoint  string
	AccessKey string
	SecretKey string
	Bucket    string // exists already
}

// Client returns a client that signs its requests.
func (s S3) Client() *awss3.Client {
	return awss3.New(awss3.Options{
		BaseEndpoint: &s.Endpoint,
		Region:       "us-east-1",
		Credentials:  credentials.NewStaticCredentialsProvider(s.AccessKey, s.SecretKey, ""),
		UsePathStyle: true,
	})
}

// servers holds what runs for the tests of one package. Each server starts when
// a test first asks for it, and later tests share it.
type servers struct {
	dir         string
	stops       []func()
	postgresURL string
	s3          *S3
}

var running *servers

// Main runs a package's tests, and then stops the servers they started. A
// package that uses StartPostgres or StartS3 calls it from TestMain.
func Main(m *testing.M) {
	os.Exit(func() int {
		dir, err := os.MkdirTemp("", "servers")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		defer os.RemoveAll(dir)
		running = &servers{dir: dir}
		defer func() {
			for _, stop := range running.stops {
				stop()
			}
		}()
		return m.Run()
	}())
}

// StartPostgres returns the URL of a database. Other tests of the package use
// the same one.
func StartPostgres(t *testing.T) string {
	t.Helper()
	postgres := find(t, postgresPath)
	if running.postgresURL != "" {
		return running.postgresURL
	}
	start(t, func(dir string) (*exec.Cmd, func(context.Context) error) {
		initdb := exec.Command(filepath.Join(filepath.Dir(postgres), "initdb"),
			"--pgdata="+dir, "--username=scm", "--auth=trust", "--encoding=UTF8", "--no-locale", "--no-sync")
		if out, err := initdb.CombinedOutput(); err != nil {
			t.Fatalf("initdb: %v\n%s", err, out)
		}
		port := freePorts(t, 1)[0]
		url := "postgres://scm@127.0.0.1:" + port + "/postgres?sslmode=disable"
		running.postgresURL = url
		cmd := exec.Command(postgres, "-D", dir, "-p", port, "-c", "listen_addresses=127.0.0.1",
			// The path of a Unix socket can't be as long as those in Bazel are.
			"-c", "unix_socket_directories=", "-c", "fsync=off")
		return cmd, func(ctx context.Context) error {
			db, err := pgx.Connect(ctx, url)
			if err != nil {
				return err
			}
			return db.Close(ctx)
		}
	})
	return running.postgresURL
}

// StartS3 returns an S3 server, which is SeaweedFS. Like Amazon's, it checks
// the signature of each request. Other tests of the package use the same one.
func StartS3(t *testing.T) S3 {
	t.Helper()
	weed := find(t, weedPath)
	if running.s3 != nil {
		return *running.s3
	}
	start(t, func(dir string) (*exec.Cmd, func(context.Context) error) {
		p := freePorts(t, 10)
		s := &S3{Endpoint: "http://127.0.0.1:" + p[0], AccessKey: "scm", SecretKey: "scm-secret", Bucket: "scm"}
		running.s3 = s
		cmd := exec.Command(weed, "mini", "-dir=.", "-ip=127.0.0.1", "-ip.bind=127.0.0.1", "-bucket="+s.Bucket,
			"-s3.port="+p[0], "-s3.port.grpc="+p[1], "-master.port="+p[2], "-master.port.grpc="+p[3],
			"-filer.port="+p[4], "-filer.port.grpc="+p[5], "-volume.port="+p[6], "-volume.port.grpc="+p[7],
			"-admin.port="+p[8], "-admin.port.grpc="+p[9], "-admin.port.legacy=0", "-admin.ui=false",
			"-s3.port.iceberg=0", "-s3.port.lance=0", "-webdav=false", "-mq.broker=false",
			"-filer.localSocket=filer.sock", "-grpc.localSocketDir=.", "-master.telemetry=false")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "AWS_ACCESS_KEY_ID="+s.AccessKey, "AWS_SECRET_ACCESS_KEY="+s.SecretKey)
		return cmd, func(ctx context.Context) error {
			// The server answers a moment before the bucket exists.
			_, err := s.Client().HeadBucket(ctx, &awss3.HeadBucketInput{Bucket: &s.Bucket})
			return err
		}
	})
	return *running.s3
}

func find(t *testing.T, path string) string {
	t.Helper()
	program := testtools.Find(t, path)
	if program == "" {
		t.Skip("this test needs a server that only Bazel provides, so run it with bazel test")
	}
	if running == nil {
		t.Fatal("this package needs a TestMain that calls testservers.Main")
	}
	return program
}

// start runs a server until Main stops it. It gets the command, and a check
// that passes once the server is ready, from a function that is given an empty
// folder. Another program can take a port before the server opens it, so if the
// server fails, this tries once more with new ports.
func start(t *testing.T, server func(dir string) (*exec.Cmd, func(context.Context) error)) {
	t.Helper()
	var err error
	for range 2 {
		dir, mkdirErr := os.MkdirTemp(running.dir, "")
		if mkdirErr != nil {
			t.Fatal(mkdirErr)
		}
		cmd, ready := server(dir)
		var stop func()
		if stop, err = run(t.Context(), cmd, ready); err == nil {
			running.stops = append(running.stops, stop)
			return
		}
		t.Log(err)
	}
	t.FailNow()
}

// run starts a command, waits until ready returns nil, and returns what stops
// the command.
func run(ctx context.Context, cmd *exec.Cmd, ready func(context.Context) error) (stop func(), err error) {
	var log bytes.Buffer
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	exited := make(chan struct{})
	go func() {
		cmd.Wait()
		close(exited)
	}()
	stop = func() {
		// Postgres takes this one to mean at once, without waiting for clients.
		cmd.Process.Signal(syscall.SIGINT)
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
			cmd.Process.Kill()
			<-exited
		}
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	for {
		err := ready(ctx)
		if err == nil {
			return stop, nil
		}
		select {
		case <-time.After(50 * time.Millisecond):
			continue
		case <-exited:
		case <-ctx.Done():
			stop()
		}
		return nil, fmt.Errorf("%s didn't start: %w\n%s", filepath.Base(cmd.Path), err, log.Bytes())
	}
}

func freePorts(t *testing.T, n int) []string {
	t.Helper()
	var ports []string
	for range n {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close() // at the end, so that all of them differ
		ports = append(ports, strconv.Itoa(l.Addr().(*net.TCPAddr).Port))
	}
	return ports
}
