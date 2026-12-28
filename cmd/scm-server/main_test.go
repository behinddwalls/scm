package main

import (
	"context"
	"crypto/rand"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
	"github.com/behinddwalls/scm/api/scm/v1/scmv1connect"
	"github.com/behinddwalls/scm/extension/auth/static"
)

// env is a set of environment variables.
type env map[string]string

func (e env) get(name string) string { return e[name] }

// freeAddress returns a local address that nothing listens on.
func freeAddress(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func TestServeOnOneMachine(t *testing.T) {
	testServe(t, env{"SCM_DATA_DIR": filepath.Join(t.TempDir(), "data")})
}

// TestServeWithServices needs the services in compose.yaml. If their addresses
// are not set, it fails in CI and is skipped elsewhere.
func TestServeWithServices(t *testing.T) {
	postgresURL, s3URL := os.Getenv("SCM_TEST_POSTGRES_URL"), os.Getenv("SCM_TEST_S3_URL")
	if postgresURL == "" || s3URL == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("SCM_TEST_POSTGRES_URL or SCM_TEST_S3_URL is not set")
		}
		t.Skip("SCM_TEST_POSTGRES_URL or SCM_TEST_S3_URL is not set")
	}
	u, err := url.Parse(s3URL)
	if err != nil {
		t.Fatal(err)
	}
	secret, _ := u.User.Password()
	t.Setenv("AWS_ACCESS_KEY_ID", u.User.Username())
	t.Setenv("AWS_SECRET_ACCESS_KEY", secret)
	u.User = nil
	testServe(t, env{
		"SCM_REFSTORE": "postgres", "SCM_POSTGRES_URL": postgresURL,
		"SCM_BLOBSTORE": "s3", "SCM_S3_ENDPOINT": u.String(), "SCM_S3_BUCKET": "scm", "SCM_S3_PATH_STYLE": "true",
	})
}

// testServe lands a change on one run of the server, and reads it on the next.
func testServe(t *testing.T, e env) {
	e["SCM_LISTEN"] = freeAddress(t)
	e["SCM_ADMIN_TOKEN"] = "admin-token"
	e["SCM_ADMIN_NAME"] = "Ada"
	e["SCM_TOKENS_FILE"] = filepath.Join(t.TempDir(), "tokens.json")
	tokens := `[{"sha256": "` + static.Hash("reader-token") + `", "name": "Rea", "access": "read", "repos": ["*"]}]`
	if err := os.WriteFile(e["SCM_TOKENS_FILE"], []byte(tokens), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), []string{"migrate"}, e.get); err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), []string{"healthcheck"}, e.get); err == nil {
		t.Error("healthcheck passed with no server running")
	}
	repo := "test-" + strings.ToLower(rand.Text()) // the services keep earlier runs
	address := "http://" + e["SCM_LISTEN"]

	var head string
	serving(t, e, func() {
		blobs := scmv1connect.NewBlobServiceClient(withToken("admin-token"), address)
		uploaded, err := blobs.UploadBlobs(t.Context(), connect.NewRequest(&scmv1.UploadBlobsRequest{Repo: repo, Contents: [][]byte{[]byte("hello")}}))
		if err != nil {
			t.Fatal(err)
		}
		create := func(base, path string) string {
			changesets := scmv1connect.NewChangesetServiceClient(withToken("admin-token"), address)
			created, err := changesets.CreateChangeset(t.Context(), connect.NewRequest(&scmv1.CreateChangesetRequest{
				Repo: repo, BaseId: base, Changes: []*scmv1.Change{{Path: path, Mode: scmv1.Mode_MODE_FILE, BlobId: uploaded.Msg.Ids[0]}},
			}))
			if err != nil {
				t.Fatal(err)
			}
			if name := created.Msg.Changeset.Author.Name; name != "Ada" {
				t.Errorf("the author is %q, want Ada", name)
			}
			return created.Msg.Changeset.Id
		}
		refs := scmv1connect.NewRefServiceClient(withToken("admin-token"), address)
		first := create("", "a")
		if _, err := refs.CreateRef(t.Context(), connect.NewRequest(&scmv1.CreateRefRequest{Repo: repo, Name: "main", ChangesetId: first})); err != nil {
			t.Fatal(err)
		}
		landed, err := refs.Land(t.Context(), connect.NewRequest(&scmv1.LandRequest{Repo: repo, Ref: "main", ChangesetId: create(first, "b"), RequestId: "one"}))
		if err != nil || landed.Msg.GetLanded() == nil {
			t.Fatalf("Land returned %v, %v", landed, err)
		}
		head = landed.Msg.GetLanded().ChangesetId
	})
	serving(t, e, func() {
		files := scmv1connect.NewFileServiceClient(withToken("reader-token"), address)
		dir, err := files.ListDirectory(t.Context(), connect.NewRequest(&scmv1.ListDirectoryRequest{Repo: repo, Revision: "main"}))
		if err != nil || dir.Msg.ChangesetId != head || len(dir.Msg.Tree.Entries) != 2 {
			t.Errorf("ListDirectory returned %v, %v, want 2 files at %s", dir, err, head)
		}
	})
}

// serving runs the server while do runs, and then stops it.
func serving(t *testing.T, e env, do func()) {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	stopped := make(chan error, 1)
	go func() { stopped <- run(ctx, nil, e.get) }()
	for start := time.Now(); run(ctx, []string{"healthcheck"}, e.get) != nil; time.Sleep(20 * time.Millisecond) {
		select {
		case err := <-stopped:
			t.Fatalf("the server stopped: %v", err)
		default:
		}
		if time.Since(start) > 20*time.Second {
			t.Fatal("the server did not get ready")
		}
	}
	do()
	stop()
	if err := <-stopped; err != nil {
		t.Errorf("the server stopped with %v", err)
	}
}

type tokenTransport string

func (token tokenTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(token))
	return http.DefaultTransport.RoundTrip(r)
}

func withToken(token string) *http.Client { return &http.Client{Transport: tokenTransport(token)} }

// TestSendsTelemetry checks that spans and metrics reach the collector that
// each is set to go to, at the latest when the server stops.
func TestSendsTelemetry(t *testing.T) {
	for name, tt := range map[string]struct {
		set  env // collector stands for the collector's address
		want []string
	}{
		"both":           {env{"OTEL_EXPORTER_OTLP_ENDPOINT": "collector"}, []string{"/v1/metrics", "/v1/traces"}},
		"own endpoint":   {env{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "collector"}, []string{"/"}},
		"one turned off": {env{"OTEL_EXPORTER_OTLP_ENDPOINT": "collector", "OTEL_METRICS_EXPORTER": "none"}, []string{"/v1/traces"}},
		"nothing":        {env{}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			got := map[string]bool{}
			collector := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				got[r.URL.Path] = true
			}))
			defer collector.Close()
			e := env{"SCM_LISTEN": freeAddress(t), "SCM_ADMIN_TOKEN": "admin-token", "SCM_DATA_DIR": t.TempDir()}
			for k, v := range tt.set {
				e[k] = strings.Replace(v, "collector", collector.URL, 1)
				t.Setenv(k, e[k]) // OpenTelemetry reads it from here
			}
			serving(t, e, func() {
				info := scmv1connect.NewServerServiceClient(withToken("admin-token"), "http://"+e["SCM_LISTEN"])
				if _, err := info.GetInfo(t.Context(), connect.NewRequest(&scmv1.GetInfoRequest{})); err != nil {
					t.Fatal(err)
				}
			})
			mu.Lock()
			defer mu.Unlock()
			if paths := slices.Sorted(maps.Keys(got)); !slices.Equal(paths, tt.want) {
				t.Errorf("the collector received %v, want %v", paths, tt.want)
			}
		})
	}
}

func TestRefusesToStart(t *testing.T) {
	for name, tt := range map[string]struct {
		args []string
		env  env
		want string
	}{
		"no admin token":      {env: env{}, want: "SCM_ADMIN_TOKEN"},
		"line break in token": {env: env{"SCM_ADMIN_TOKEN": "x\n"}, want: "white space"},
		"unknown ref store":   {env: env{"SCM_REFSTORE": "mysql"}, want: "SCM_REFSTORE"},
		"unknown blob store":  {env: env{"SCM_BLOBSTORE": "gcs"}, want: "SCM_BLOBSTORE"},
		"no database":         {env: env{"SCM_REFSTORE": "postgres"}, want: "SCM_POSTGRES_URL"},
		"no bucket":           {env: env{"SCM_BLOBSTORE": "s3"}, want: "SCM_S3_BUCKET"},
		"bad path style":      {env: env{"SCM_S3_PATH_STYLE": "maybe"}, want: "SCM_S3_PATH_STYLE"},
		"no tokens file":      {env: env{"SCM_ADMIN_TOKEN": "x", "SCM_TOKENS_FILE": "/nowhere"}, want: "/nowhere"},
		"telemetry protocol":  {env: env{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://x", "OTEL_EXPORTER_OTLP_PROTOCOL": "grpc"}, want: "http/protobuf"},
		"telemetry exporter":  {env: env{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://x", "OTEL_METRICS_EXPORTER": "prometheus"}, want: "OTEL_METRICS_EXPORTER"},
		"unknown command":     {args: []string{"start"}, want: "unknown command"},
		"nothing to recover":  {args: []string{"recover", "demo", "main"}, env: env{"SCM_DATA_DIR": t.TempDir()}, want: "no ref main"},
		"recover what":        {args: []string{"recover", "demo"}, want: "a repository and a ref"},
		"extra argument":      {args: []string{"serve", "now"}, want: "no arguments"},
	} {
		err := run(t.Context(), tt.args, tt.env.get)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: got %v, want an error about %s", name, err, tt.want)
		}
	}
}
