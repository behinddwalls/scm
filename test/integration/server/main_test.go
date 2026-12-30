// Package server_test runs the library on a real Postgres and a real S3 server.
package server_test

import (
	crand "crypto/rand"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/behinddwalls/scm/server/extension/blobstore"
	"github.com/behinddwalls/scm/server/extension/blobstore/s3"
	"github.com/behinddwalls/scm/server/extension/refstore"
	"github.com/behinddwalls/scm/server/extension/refstore/postgres"
	"github.com/behinddwalls/scm/test/testutil/testservers"
	"github.com/behinddwalls/scm/test/testutil/teststores"
)

func TestMain(m *testing.M) { testservers.Main(m) }

// newServiceStores returns factories for empty stores on Postgres and S3.
func newServiceStores(t *testing.T) (teststores.Blobs, teststores.Refs) {
	t.Helper()
	db, err := pgxpool.New(t.Context(), testservers.StartPostgres(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if err := postgres.Migrate(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	server := testservers.StartS3(t)
	run := "test-" + strings.ToLower(crand.Text()) + "-" // other tests use the same services
	return func(repo string) (blobstore.Store, error) { return s3.New(server.Client(), server.Bucket, run+repo) },
		func(repo string) (refstore.Store, error) { return postgres.New(db, run+repo), nil }
}
