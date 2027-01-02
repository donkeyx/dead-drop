package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"embed"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"time"
)

// Forward-only Postgres migrations. Files are NNNNNN_short_name.up.sql, applied
// in order and recorded in deaddrop.schema_migrations. Each one runs in its own
// transaction unless it starts with the marker "-- dead-drop:no-transaction",
// which CREATE INDEX CONCURRENTLY needs. There are no down migrations: fix a
// bad one with a new one, and never edit a migration that has run anywhere
// that matters.
//
// In prod the Helm pre-install/pre-upgrade hook runs "dead-drop migrate".
// serve and expire don't migrate there, serve just checks the version.

//go:embed migrations/*.up.sql
var migrationFS embed.FS

// migrationLockID is the advisory lock key that serialises migration runs.
const migrationLockID int64 = 0x6465616464726f70

const noTxMarker = "-- dead-drop:no-transaction"

// defaultLockTimeout caps how long a migration waits for a table lock, so a
// long-running query can't make it queue and block everything behind it.
const defaultLockTimeout = "5s"

type migration struct {
	version int64
	name    string
	sql     string
	noTx    bool
}

func loadMigrations() ([]migration, error) {
	return loadMigrationsFS(migrationFS)
}

func loadMigrationsFS(fsys fs.FS) ([]migration, error) {
	names, err := fs.Glob(fsys, "migrations/*.up.sql")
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
		body, err := fs.ReadFile(fsys, path)
		if err != nil {
			return nil, err
		}
		out = append(out, migration{version: v, name: name, sql: string(body), noTx: hasNoTxMarker(string(body))})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("store: no migrations embedded")
	}
	return out, nil
}

// hasNoTxMarker looks for the marker on its own line in the leading comments.
func hasNoTxMarker(body string) bool {
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "--") {
			return false
		}
		if line == noTxMarker {
			return true
		}
	}
	return false
}

// RequiredSchemaVersion is the newest embedded migration version.
func RequiredSchemaVersion() (int64, error) {
	m, err := loadMigrations()
	if err != nil {
		return 0, err
	}
	return m[len(m)-1].version, nil
}

func lockTimeout() string {
	if v := strings.TrimSpace(os.Getenv("DEADDROP_MIGRATION_LOCK_TIMEOUT")); v != "" {
		return v
	}
	return defaultLockTimeout
}

// MigratePostgres applies any migrations not yet recorded and returns the
// names of the ones it applied. It holds a session advisory lock on one
// dedicated connection for the whole run, so two runs take turns.
func MigratePostgres(ctx context.Context, databaseURL string) ([]string, error) {
	if strings.TrimSpace(databaseURL) == "" {
		return nil, fmt.Errorf("store: empty postgres database URL")
	}
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	return migratePostgres(ctx, db)
}

func migratePostgres(ctx context.Context, db *sql.DB) ([]string, error) {
	migrations, err := loadMigrations()
	if err != nil {
		return nil, err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, "SELECT set_config('lock_timeout', $1, false)", lockTimeout()); err != nil {
		return nil, fmt.Errorf("store: set lock_timeout: %w", err)
	}
	if _, err := conn.ExecContext(ctx, "SELECT pg_advisory_lock($1)", migrationLockID); err != nil {
		return nil, fmt.Errorf("store: migration lock: %w", err)
	}
	defer func() {
		uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := conn.ExecContext(uctx, "SELECT pg_advisory_unlock($1)", migrationLockID); err != nil {
			// Don't hand a connection that still holds the lock back to the pool.
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}()

	// Bootstrap. CREATE TABLE IF NOT EXISTS isn't concurrency safe, hence the lock.
	if _, err := conn.ExecContext(ctx, `
CREATE SCHEMA IF NOT EXISTS deaddrop;
CREATE TABLE IF NOT EXISTS deaddrop.schema_migrations (
  version    BIGINT PRIMARY KEY,
  name       TEXT NOT NULL,
  applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
);`); err != nil {
		return nil, fmt.Errorf("store: create schema_migrations: %w", err)
	}

	applied := map[int64]bool{}
	rows, err := conn.QueryContext(ctx, "SELECT version FROM deaddrop.schema_migrations")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			rows.Close()
			return nil, err
		}
		applied[v] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	var ran []string
	for _, m := range migrations {
		if applied[m.version] {
			continue
		}
		if err := applyMigration(ctx, conn, m); err != nil {
			return ran, err
		}
		ran = append(ran, m.name)
	}
	return ran, nil
}

func applyMigration(ctx context.Context, conn *sql.Conn, m migration) error {
	record := "INSERT INTO deaddrop.schema_migrations (version, name) VALUES ($1, $2)"
	if m.noTx {
		// A failed CREATE INDEX CONCURRENTLY leaves an invalid index behind.
		// Drop it before retrying, the migration isn't recorded so it runs again.
		if _, err := conn.ExecContext(ctx, m.sql); err != nil {
			return fmt.Errorf("store: migration %s: %w", m.name, err)
		}
		if _, err := conn.ExecContext(ctx, record, m.version, m.name); err != nil {
			return fmt.Errorf("store: record migration %s: %w", m.name, err)
		}
		return nil
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, m.sql); err != nil {
		return fmt.Errorf("store: migration %s: %w", m.name, err)
	}
	if _, err := tx.ExecContext(ctx, record, m.version, m.name); err != nil {
		return fmt.Errorf("store: record migration %s: %w", m.name, err)
	}
	return tx.Commit()
}

// SchemaVersion returns the newest recorded migration, or 0 if none have run
// (including when schema_migrations doesn't exist yet).
func (s *Postgres) SchemaVersion(ctx context.Context) (int64, error) {
	var exists bool
	if err := s.db.QueryRowContext(ctx, "SELECT to_regclass('deaddrop.schema_migrations') IS NOT NULL").Scan(&exists); err != nil {
		return 0, err
	}
	if !exists {
		return 0, nil
	}
	var v sql.NullInt64
	if err := s.db.QueryRowContext(ctx, "SELECT max(version) FROM deaddrop.schema_migrations").Scan(&v); err != nil {
		return 0, err
	}
	return v.Int64, nil
}
