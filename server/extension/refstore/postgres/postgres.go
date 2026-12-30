// Package postgres stores refs in a Postgres database. Any number of servers
// can use the database at once.
//
// A finished write is as safe as Postgres makes it. Leave synchronous_commit
// on, connect to the primary only, and if a standby may take over, replicate to
// it synchronously. Otherwise a crash can undo a ref that has already moved.
package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/behinddwalls/scm/server/extension/refstore"
)

// The "C" collation compares text by its bytes, which is the order that List
// needs.
const schema = `
CREATE TABLE IF NOT EXISTS refs (
	repo      TEXT COLLATE "C" NOT NULL,
	name      TEXT COLLATE "C" NOT NULL,
	version   BIGINT           NOT NULL,
	changeset TEXT             NOT NULL,
	entry     BYTEA            NOT NULL,
	PRIMARY KEY (repo, name)
);
-- Databases from before 2026-12-28 have this column, which nothing ever set.
ALTER TABLE refs DROP COLUMN IF EXISTS deleted`

// migrationLock is an arbitrary number that names the advisory lock held while
// the schema changes.
const migrationLock = 7265667300

// Migrate creates the table that New needs, or does nothing if it is there. It
// is safe to run from several servers at once.
func Migrate(ctx context.Context, db *pgxpool.Pool) error {
	err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		// CREATE TABLE IF NOT EXISTS can still fail when two of them race.
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", int64(migrationLock)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, schema)
		return err
	})
	if err != nil {
		return fmt.Errorf("migrate ref store: %w", err)
	}
	return nil
}

type store struct {
	db   *pgxpool.Pool
	repo string
}

// New returns the Store for one repository in a database that Migrate has
// prepared. Any number of repositories can share a database.
func New(db *pgxpool.Pool, repo string) refstore.Store {
	return &store{db: db, repo: repo}
}

const columns = "name, version, changeset, entry"

func scan(row pgx.Row) (refstore.Ref, error) {
	var ref refstore.Ref
	var changeset string
	if err := row.Scan(&ref.Name, &ref.Version, &changeset, &ref.Entry); err != nil {
		return refstore.Ref{}, err
	}
	return ref, ref.Changeset.UnmarshalText([]byte(changeset))
}

func (s *store) Get(ctx context.Context, name string) (refstore.Ref, error) {
	if err := refstore.ValidateName(name); err != nil {
		return refstore.Ref{}, err
	}
	ref, err := scan(s.db.QueryRow(ctx,
		"SELECT "+columns+" FROM refs WHERE repo = $1 AND name = $2", s.repo, name))
	if errors.Is(err, pgx.ErrNoRows) {
		err = refstore.ErrNotFound
	}
	if err != nil {
		return refstore.Ref{}, fmt.Errorf("get ref %s: %w", name, err)
	}
	return ref, nil
}

func (s *store) Create(ctx context.Context, ref refstore.Ref) error {
	return s.write(ctx, "create", ref, refstore.ErrAlreadyExists,
		"INSERT INTO refs (repo, "+columns+") VALUES ($1, $2, $3, $4, $5) ON CONFLICT DO NOTHING")
}

// Update relies on Postgres checking the condition again after waiting for
// another update of the same row, so of two updates from one version only the
// first changes it.
func (s *store) Update(ctx context.Context, ref refstore.Ref, oldVersion int64) error {
	return s.write(ctx, "update", ref, refstore.ErrVersionMismatch,
		"UPDATE refs SET version = $3, changeset = $4, entry = $5 WHERE repo = $1 AND name = $2 AND version = $6",
		oldVersion)
}

// write runs a statement that changes one row, or none if its condition does
// not hold, which it reports as unmet. The statement's first five parameters are
// the repository and the ref's columns, and extra holds the rest.
func (s *store) write(ctx context.Context, op string, ref refstore.Ref, unmet error, query string, extra ...any) error {
	if err := refstore.ValidateName(ref.Name); err != nil {
		return err
	}
	entry := ref.Entry
	if entry == nil {
		entry = []byte{} // nil would be stored as NULL
	}
	args := append([]any{s.repo, ref.Name, ref.Version, ref.Changeset.String(), entry}, extra...)
	result, err := s.db.Exec(ctx, query, args...)
	if err == nil && result.RowsAffected() == 0 {
		err = unmet
	}
	if err != nil {
		return fmt.Errorf("%s ref %s: %w", op, ref.Name, err)
	}
	return nil
}

func (s *store) List(ctx context.Context, prefix, after string, limit int) ([]refstore.Ref, error) {
	if err := refstore.ValidateList(prefix, after, limit); err != nil {
		return nil, err
	}
	// Names with the same prefix are next to each other, so the first name
	// without it ends the list.
	rows, err := s.db.Query(ctx,
		"SELECT "+columns+" FROM refs WHERE repo = $1 AND name >= $2 AND name > $3 ORDER BY name LIMIT $4",
		s.repo, prefix, after, limit)
	if err != nil {
		return nil, fmt.Errorf("list refs: %w", err)
	}
	defer rows.Close()
	var refs []refstore.Ref
	for rows.Next() {
		ref, err := scan(rows)
		if err != nil {
			return nil, fmt.Errorf("list refs: %w", err)
		}
		if !strings.HasPrefix(ref.Name, prefix) {
			break
		}
		refs = append(refs, ref)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list refs: %w", err)
	}
	return refs, nil
}
