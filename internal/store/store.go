// Package store keeps audit findings in an embedded SQLite database, so they
// have a history: when they were first seen, whether someone snoozed them,
// and when they went away.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // pure-Go driver, no CGO
)

//go:embed migrations/*.sql
var migrations embed.FS

// Database file names inside the data directory. Demo findings live in their
// own file so they never mix with real ones.
const (
	FileName     = "torqbit.db"
	DemoFileName = "torqbit-demo.db"
)

// Errors for callers to tell apart.
var (
	ErrNotFound = errors.New("not found")
	ErrResolved = errors.New("the finding is already resolved")
)

// Store is the findings database. It is safe for concurrent use, also by
// several processes on one machine.
type Store struct {
	db  *sql.DB
	now func() time.Time
}

// Open creates or upgrades the database in dir. New files are readable only
// by the current user.
func Open(ctx context.Context, dir string, demo bool) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("data directory: %w", err)
	}
	name := FileName
	if demo {
		name = DemoFileName
	}
	p, err := filepath.Abs(filepath.Join(dir, name))
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("data directory: %w", err)
	}
	f.Close()

	uri := filepath.ToSlash(p)
	if !strings.HasPrefix(uri, "/") {
		uri = "/" + uri // Windows drive letter
	}
	// Temporary tables stay in memory: containers have a read-only root.
	dsn := url.URL{Scheme: "file", Path: uri, RawQuery: url.Values{
		"_pragma": {"busy_timeout(10000)", "journal_mode(WAL)", "foreign_keys(1)", "temp_store(MEMORY)"},
		"_txlock": {"immediate"},
	}.Encode()}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, now: time.Now}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("open %s: %w", p, err)
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// migrate applies migrations/NNNN_*.sql in order. PRAGMA user_version holds
// the number of the last one applied.
func (s *Store) migrate(ctx context.Context) error {
	files, err := migrations.ReadDir("migrations")
	if err != nil {
		return err
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		var version int
		if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
			return err
		}
		if version > len(files) {
			return fmt.Errorf("database schema version %d is newer than this torqbit supports (%d); upgrade torqbit", version, len(files))
		}
		for i, f := range files[version:] {
			raw, err := migrations.ReadFile(path.Join("migrations", f.Name()))
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, string(raw)); err != nil {
				return fmt.Errorf("migration %s: %w", f.Name(), err)
			}
			if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", version+i+1)); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // no-op after Commit
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}
