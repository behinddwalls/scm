package main

import (
	"testing"

	"github.com/behinddwalls/scm/internal/testtools/testservers"
)

// This file starts Postgres and an S3 server with a package that only this
// repository can import. Leave it out of a copy.

func TestMain(m *testing.M) { testservers.Main(m) }

func TestServeWithServices(t *testing.T) {
	s3 := testservers.StartS3(t)
	t.Setenv("AWS_ACCESS_KEY_ID", s3.AccessKey)
	t.Setenv("AWS_SECRET_ACCESS_KEY", s3.SecretKey)
	testServe(t, env{
		"SCM_REFSTORE": "postgres", "SCM_POSTGRES_URL": testservers.StartPostgres(t),
		"SCM_BLOBSTORE": "s3", "SCM_S3_ENDPOINT": s3.Endpoint, "SCM_S3_BUCKET": s3.Bucket, "SCM_S3_PATH_STYLE": "true",
	})
}
