package repo

import (
	"context"
	crand "crypto/rand"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/behinddwalls/scm/extension/blobstore"
	"github.com/behinddwalls/scm/extension/blobstore/disk"
	"github.com/behinddwalls/scm/extension/blobstore/s3"
	"github.com/behinddwalls/scm/extension/refstore"
	"github.com/behinddwalls/scm/extension/refstore/postgres"
	"github.com/behinddwalls/scm/extension/refstore/sqlite"
	"github.com/behinddwalls/scm/object"
)

var ada = Person{Name: "Ada", Email: "ada@example.com"}

type blobFactory func(repo string) (blobstore.Store, error)

func (f blobFactory) For(c blobstore.Config) (blobstore.Store, error) { return f(c.Repo) }

type refFactory func(repo string) (refstore.Store, error)

func (f refFactory) For(c refstore.Config) (refstore.Store, error) { return f(c.Repo) }

// newStores returns factories for empty stores on the local disk.
func newStores(t *testing.T) (blobFactory, refFactory) {
	t.Helper()
	dir := t.TempDir()
	db, err := sqlite.Open(t.Context(), filepath.Join(dir, "refs.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return func(repo string) (blobstore.Store, error) { return disk.New(filepath.Join(dir, "blobs", repo)) },
		func(repo string) (refstore.Store, error) { return sqlite.New(db, repo), nil }
}

// newServiceStores returns factories for empty stores on the services in
// compose.yaml. If their addresses are not set, it fails the test in CI and
// skips it elsewhere.
func newServiceStores(t *testing.T) (blobFactory, refFactory) {
	t.Helper()
	postgresURL, s3URL := os.Getenv("SCM_TEST_POSTGRES_URL"), os.Getenv("SCM_TEST_S3_URL")
	if postgresURL == "" || s3URL == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("SCM_TEST_POSTGRES_URL or SCM_TEST_S3_URL is not set")
		}
		t.Skip("SCM_TEST_POSTGRES_URL or SCM_TEST_S3_URL is not set")
	}
	db, err := pgxpool.New(t.Context(), postgresURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if err := postgres.Migrate(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(s3URL)
	if err != nil {
		t.Fatal(err)
	}
	secret, _ := u.User.Password()
	client := awss3.New(awss3.Options{
		Region:       "us-east-1",
		BaseEndpoint: aws.String(u.Scheme + "://" + u.Host),
		UsePathStyle: true,
		Credentials:  credentials.NewStaticCredentialsProvider(u.User.Username(), secret, ""),
	})
	run := "test-" + strings.ToLower(crand.Text()) + "-" // the services keep earlier runs
	return func(repo string) (blobstore.Store, error) { return s3.New(client, "scm", run+repo) },
		func(repo string) (refstore.Store, error) { return postgres.New(db, run+repo), nil }
}

func openRepo(t *testing.T, blobs blobFactory, refs refFactory) *Repo {
	t.Helper()
	s, err := NewService(Options{Blobs: blobs, Refs: refs, MaxBlobSize: 32 << 20})
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.Repo("test")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func newRepo(t *testing.T) *Repo {
	t.Helper()
	blobs, refs := newStores(t)
	return openRepo(t, blobs, refs)
}

// write returns the change that puts text at a path, storing it if needed.
func write(t *testing.T, r *Repo, path, text string) object.Change {
	t.Helper()
	ids, err := r.PutBlobs(t.Context(), [][]byte{[]byte(text)})
	if err != nil {
		t.Fatal(err)
	}
	return object.Change{Path: path, Mode: object.ModeFile, ID: ids[0]}
}

func remove(path string) object.Change { return object.Change{Path: path, Deleted: true} }

func commit(t *testing.T, r *Repo, base object.ID, changes ...object.Change) object.ID {
	t.Helper()
	id, _, err := r.CreateChangeset(t.Context(), ada, NewChange{Base: base, Changes: changes, Message: "change"})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// startMain makes a first changeset with some files and points main at it.
func startMain(t *testing.T, r *Repo, files ...string) object.ID {
	t.Helper()
	var changes []object.Change
	for _, f := range files {
		changes = append(changes, write(t, r, f, "original "+f))
	}
	id := commit(t, r, object.ID{}, changes...)
	if _, err := r.CreateRef(t.Context(), ada, MainRef, id); err != nil {
		t.Fatal(err)
	}
	return id
}

func land(t *testing.T, r *Repo, id object.ID, requestID string) LandResult {
	t.Helper()
	result, err := r.Land(t.Context(), ada, LandRequest{Ref: MainRef, Changeset: id, RequestID: requestID})
	if err != nil {
		t.Fatalf("land: %v", err)
	}
	return result
}

// files returns every file in a changeset, by path, with its text.
func files(t *testing.T, r *Repo, id object.ID) map[string]string {
	t.Helper()
	s := r.reader()
	c, err := s.changeset(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	var walk func(tree object.ID, prefix string)
	walk = func(tree object.ID, prefix string) {
		dir, err := s.tree(t.Context(), tree)
		if err != nil {
			t.Fatal(err)
		}
		if len(dir.Entries) == 0 && prefix != "" {
			t.Errorf("directory %s is empty", prefix)
		}
		for _, e := range dir.Entries {
			if e.Mode == object.ModeDir {
				walk(e.ID, prefix+e.Name+"/")
				continue
			}
			_, rc, err := r.OpenBlob(t.Context(), e.ID)
			if err != nil {
				t.Fatal(err)
			}
			text, err := io.ReadAll(rc)
			if err := errors.Join(err, rc.Close()); err != nil {
				t.Fatal(err)
			}
			out[prefix+e.Name] = string(text)
		}
	}
	walk(c.Tree, "")
	return out
}

func mainHead(t *testing.T, r *Repo) object.ID {
	t.Helper()
	ref, err := r.Ref(t.Context(), MainRef)
	if err != nil {
		t.Fatal(err)
	}
	return ref.Changeset
}

var errInjected = errors.New("injected failure")

// flaky makes storage calls fail at random: sometimes before they do anything,
// and sometimes after they have taken effect, like a lost reply.
type flaky struct{ rate float64 }

func (f flaky) call(op func() error) error {
	if rand.Float64() < f.rate {
		return fmt.Errorf("before: %w", errInjected)
	}
	if err := op(); err != nil {
		return err
	}
	if rand.Float64() < f.rate {
		return fmt.Errorf("after: %w", errInjected)
	}
	return nil
}

type flakyBlobs struct {
	blobstore.Store
	flaky
}

func (f flakyBlobs) Put(ctx context.Context, key string, r io.Reader) error {
	return f.call(func() error { return f.Store.Put(ctx, key, r) })
}

func (f flakyBlobs) Get(ctx context.Context, key string) (rc io.ReadCloser, err error) {
	if rand.Float64() < f.rate {
		return nil, errInjected
	}
	return f.Store.Get(ctx, key)
}

type flakyRefs struct {
	refstore.Store
	flaky
}

func (f flakyRefs) Get(ctx context.Context, name string) (ref refstore.Ref, err error) {
	err = f.call(func() error { ref, err = f.Store.Get(ctx, name); return err })
	return ref, err
}

func (f flakyRefs) Create(ctx context.Context, ref refstore.Ref) error {
	return f.call(func() error { return f.Store.Create(ctx, ref) })
}

func (f flakyRefs) Update(ctx context.Context, ref refstore.Ref, old int64) error {
	return f.call(func() error { return f.Store.Update(ctx, ref, old) })
}

// openFlakyRepo opens a repository on a server of its own, whose storage calls
// fail at the given rate.
func openFlakyRepo(t *testing.T, blobs blobFactory, refs refFactory, rate float64) *Repo {
	t.Helper()
	return openRepo(t,
		func(repo string) (blobstore.Store, error) {
			s, err := blobs(repo)
			return flakyBlobs{s, flaky{rate}}, err
		},
		func(repo string) (refstore.Store, error) {
			s, err := refs(repo)
			return flakyRefs{s, flaky{rate}}, err
		})
}
