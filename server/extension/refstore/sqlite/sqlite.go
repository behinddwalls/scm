// Package sqlite stores refs in a SQLite database. It suits one machine: only
// one server may use the database file at a time.
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"

	_ "modernc.org/sqlite" // the database/sql driver

	"github.com/behinddwalls/scm/server/extension/refstore"
)

// SQLite compares text by its bytes unless told otherwise, which is the order
// that List needs.
const schema = `
CREATE TABLE IF NOT EXISTS refs (
	repo      TEXT    NOT NULL,
	name      TEXT    NOT NULL,
	version   INTEGER NOT NULL,
	changeset TEXT    NOT NULL,
	entry     BLOB    NOT NULL,
	PRIMARY KEY (repo, name)
) WITHOUT ROWID`

// Open opens the database file at path, creating it and its table if needed.
func Open(ctx context.Context, path string) (*sql.DB, error) {
	settings := url.Values{"_pragma": {
		"busy_timeout(10000)", // wait for another writer instead of failing
		"journal_mode(WAL)",   // let reads run during a write
		"synchronous(FULL)",   // a finished write survives a power cut
	}}
	dsn := url.URL{Scheme: "file", Opaque: (&url.URL{Path: path}).EscapedPath(), RawQuery: settings.Encode()}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	if err := prepare(ctx, db); err != nil {
		return nil, errors.Join(fmt.Errorf("open %s: %w", path, err), db.Close())
	}
	return db, nil
}

func prepare(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, schema); err != nil {
		return err
	}
	// Databases from before 2026-12-28 have this column, which nothing ever set.
	var old bool
	err := db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM pragma_table_info('refs') WHERE name = 'deleted')").Scan(&old)
	if err == nil && old {
		_, err = db.ExecContext(ctx, "ALTER TABLE refs DROP COLUMN deleted")
	}
	return err
}

type store struct {
	db   *sql.DB
	repo string
}

// New returns the Store for one repository in a database from Open. Any number
// of repositories can share a database.
func New(db *sql.DB, repo string) refstore.Store {
	return &store{db: db, repo: repo}
}

const columns = "name, version, changeset, entry"

func scan(row interface{ Scan(...any) error }) (refstore.Ref, error) {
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
	ref, err := scan(s.db.QueryRowContext(ctx,
		"SELECT "+columns+" FROM refs WHERE repo = ? AND name = ?", s.repo, name))
	if errors.Is(err, sql.ErrNoRows) {
		err = refstore.ErrNotFound
	}
	if err != nil {
		return refstore.Ref{}, fmt.Errorf("get ref %s: %w", name, err)
	}
	return ref, nil
}

func (s *store) Create(ctx context.Context, ref refstore.Ref) error {
	if err := refstore.ValidateName(ref.Name); err != nil {
		return err
	}
	return s.write(ctx, "create", ref, refstore.ErrAlreadyExists,
		"INSERT INTO refs (repo, "+columns+") VALUES (?, ?, ?, ?, ?) ON CONFLICT DO NOTHING",
		s.repo, ref.Name, ref.Version, ref.Changeset.String(), entry(ref))
}

func (s *store) Update(ctx context.Context, ref refstore.Ref, oldVersion int64) error {
	if err := refstore.ValidateName(ref.Name); err != nil {
		return err
	}
	return s.write(ctx, "update", ref, refstore.ErrVersionMismatch,
		"UPDATE refs SET version = ?, changeset = ?, entry = ? WHERE repo = ? AND name = ? AND version = ?",
		ref.Version, ref.Changeset.String(), entry(ref), s.repo, ref.Name, oldVersion)
}

// entry keeps a nil slice from being stored as NULL.
func entry(ref refstore.Ref) []byte { return append([]byte{}, ref.Entry...) }

// write runs a statement that changes one row, or none if its condition does
// not hold, which it reports as unmet.
func (s *store) write(ctx context.Context, op string, ref refstore.Ref, unmet error, query string, args ...any) error {
	result, err := s.db.ExecContext(ctx, query, args...)
	if err == nil {
		var n int64
		if n, err = result.RowsAffected(); err == nil && n == 0 {
			err = unmet
		}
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
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+columns+" FROM refs WHERE repo = ? AND name >= ? AND name > ? ORDER BY name LIMIT ?",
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
