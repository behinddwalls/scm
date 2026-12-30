package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/behinddwalls/scm/server/extension/blobstore"
	"github.com/behinddwalls/scm/server/extension/blobstore/disk"
	"github.com/behinddwalls/scm/server/extension/blobstore/s3"
	"github.com/behinddwalls/scm/server/extension/refstore"
	"github.com/behinddwalls/scm/server/extension/refstore/postgres"
	"github.com/behinddwalls/scm/server/extension/refstore/sqlite"
)

// startTime is how long the server waits at the start for a store to answer.
const startTime = 15 * time.Second

// blobFactory opens the blob store of each repository once and keeps it.
type blobFactory struct {
	open   func(repo string) (blobstore.Store, error)
	mu     sync.Mutex
	stores map[string]blobstore.Store
}

func (f *blobFactory) For(c blobstore.Config) (blobstore.Store, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s, ok := f.stores[c.Repo]; ok {
		return s, nil
	}
	s, err := f.open(c.Repo)
	if err != nil {
		return nil, err
	}
	if f.stores == nil {
		f.stores = map[string]blobstore.Store{}
	}
	f.stores[c.Repo] = s
	return s, nil
}

func newBlobs(ctx context.Context, c config) (blobstore.Factory, error) {
	if c.blobStore == "disk" {
		dir := filepath.Join(c.dataDir, "blobs")
		// Finding out now that this is not allowed beats failing on a request.
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		return &blobFactory{open: func(repo string) (blobstore.Store, error) {
			return disk.New(filepath.Join(dir, repo))
		}}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, startTime)
	defer cancel()
	settings, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(c.s3Region))
	if err != nil {
		return nil, fmt.Errorf("S3 settings: %w", err)
	}
	client := awss3.NewFromConfig(settings, func(o *awss3.Options) {
		if c.s3Endpoint != "" {
			o.BaseEndpoint = aws.String(c.s3Endpoint)
		}
		o.UsePathStyle = c.s3PathStyle
	})
	// Finding out now beats failing on the first request.
	if _, err := client.HeadBucket(ctx, &awss3.HeadBucketInput{Bucket: aws.String(c.s3Bucket)}); err != nil {
		return nil, fmt.Errorf("S3 bucket %s: %w", c.s3Bucket, err)
	}
	return &blobFactory{open: func(repo string) (blobstore.Store, error) {
		return s3.New(client, c.s3Bucket, repo)
	}}, nil
}

// refFactory opens the ref store of a repository, which costs nothing because
// they all share one database.
type refFactory func(repo string) refstore.Store

func (f refFactory) For(c refstore.Config) (refstore.Store, error) { return f(c.Repo), nil }

func newRefs(ctx context.Context, c config) (_ refstore.Factory, closeRefs func(), _ error) {
	ctx, cancel := context.WithTimeout(ctx, startTime)
	defer cancel()
	if c.refStore == "sqlite" {
		if err := os.MkdirAll(c.dataDir, 0o755); err != nil {
			return nil, nil, err
		}
		db, err := sqlite.Open(ctx, filepath.Join(c.dataDir, "refs.db"))
		if err != nil {
			return nil, nil, err
		}
		return refFactory(func(repo string) refstore.Store { return sqlite.New(db, repo) }), func() { db.Close() }, nil
	}
	db, err := openPostgres(ctx, c)
	if err != nil {
		return nil, nil, err
	}
	return refFactory(func(repo string) refstore.Store { return postgres.New(db, repo) }), db.Close, nil
}

func openPostgres(ctx context.Context, c config) (*pgxpool.Pool, error) {
	db, err := pgxpool.New(ctx, c.postgresURL)
	if err != nil {
		return nil, fmt.Errorf("SCM_POSTGRES_URL: %w", err)
	}
	if err := db.Ping(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("connect to Postgres: %w", err)
	}
	return db, nil
}

// migrate prepares the database. The other stores prepare themselves.
func migrate(ctx context.Context, c config) error {
	if c.refStore != "postgres" {
		return nil
	}
	db, err := openPostgres(ctx, c)
	if err != nil {
		return err
	}
	defer db.Close()
	return postgres.Migrate(ctx, db)
}
