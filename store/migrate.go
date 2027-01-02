package store

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"strconv"
	"strings"
)

// Forward-only Postgres migrations. Files are NNNNNN_short_name.up.sql, applied
// in order, each in its own transaction, and recorded in
// deaddrop.schema_migrations. There are no down migrations: fix a bad one with
// a new one, and never edit a migration that has run anywhere that matters.

//go:embed migrations/*.up.sql
var migrationFS embed.FS

// migrationLockID is the advisory lock key that serialises migrations across
// replicas starting at the same time.
const migrationLockID int64 = 0x6465616464726f70

type migration struct {
	version int64
	name    string
	sql     string
}

func loadMigrations() ([]migration, error) {
	names, err := fs.Glob(migrationFS, "migrations/*.up.sql")
	if err != nil {
		return nil, err
	}
	var out []migration
	for _, path := range names {
		name := strings.TrimPrefix(path, "migrations/")
		prefix, _, ok := strings.Cut(name, "_")
		if !ok {
			return nil, fmt.Errorf("store: migration %s: want NNNNNN_short_name.up.sql", name)
		}
		v, err := strconv.ParseInt(prefix, 10, 64)
		if err != nil || v <= 0 {
			return nil, fmt.Errorf("store: migration %s: bad version prefix", name)
		}
		if n := len(out); n > 0 && out[n-1].version >= v {
			return nil, fmt.Errorf("store: migration %s: version %d is not after %d", name, v, out[n-1].version)
		}
		body, err := migrationFS.ReadFile(path)
		if err != nil {
			return nil, err
		}
		out = append(out, migration{version: v, name: name, sql: string(body)})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("store: no migrations embedded")
	}
	return out, nil
}

// migratePostgres applies any migrations not yet recorded. Each migration runs
// in its own transaction that first takes a transaction-level advisory lock, so
// replicas starting together take turns and the second one finds nothing to do.
// The lock goes away with the transaction, so it can't leak back into the pool.
func migratePostgres(ctx context.Context, db *sql.DB) error {
	migrations, err := loadMigrations()
	if err != nil {
		return err
	}

	// Bootstrap under the same lock so two fresh replicas don't race on
	// CREATE TABLE IF NOT EXISTS (which isn't concurrency safe in Postgres).
	if err := inLockedTx(ctx, db, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
CREATE SCHEMA IF NOT EXISTS deaddrop;
CREATE TABLE IF NOT EXISTS deaddrop.schema_migrations (
  version    BIGINT PRIMARY KEY,
  name       TEXT NOT NULL,
  applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
);`)
		return err
	}); err != nil {
		return fmt.Errorf("store: create schema_migrations: %w", err)
	}

	for _, m := range migrations {
		if err := inLockedTx(ctx, db, func(tx *sql.Tx) error {
			var done bool
			if err := tx.QueryRowContext(ctx,
				`SELECT EXISTS (SELECT 1 FROM deaddrop.schema_migrations WHERE version = $1)`,
				m.version).Scan(&done); err != nil {
				return err
			}
			if done {
				return nil
			}
			if _, err := tx.ExecContext(ctx, m.sql); err != nil {
				return fmt.Errorf("store: migration %s: %w", m.name, err)
			}
			_, err := tx.ExecContext(ctx,
				`INSERT INTO deaddrop.schema_migrations (version, name) VALUES ($1, $2)`, m.version, m.name)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

func inLockedTx(ctx context.Context, db *sql.DB, fn func(tx *sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, migrationLockID); err != nil {
		return fmt.Errorf("store: migration lock: %w", err)
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}
