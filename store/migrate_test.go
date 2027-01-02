package store

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// legacySchema is exactly what the old inline migrate() ran at startup.
const legacySchema = `
CREATE SCHEMA IF NOT EXISTS deaddrop;
CREATE TABLE IF NOT EXISTS deaddrop.secrets (
  id          TEXT PRIMARY KEY,
  blob        BYTEA NOT NULL,
  created_at  TIMESTAMPTZ NOT NULL,
  expires_at  TIMESTAMPTZ NOT NULL,
  burn        BOOLEAN NOT NULL,
  size        BIGINT NOT NULL,
  fmt_version SMALLINT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_secrets_expires ON deaddrop.secrets(expires_at);
CREATE TABLE IF NOT EXISTS deaddrop.stats (
  name  TEXT PRIMARY KEY,
  value BIGINT NOT NULL DEFAULT 0
);
`

// freshDatabase makes an empty database for one test and returns its URL.
func freshDatabase(t *testing.T) string {
	t.Helper()
	base := os.Getenv("DEADDROP_TEST_DATABASE_URL")
	if base == "" {
		t.Skip("set DEADDROP_TEST_DATABASE_URL to run postgres integration tests")
	}
	admin, err := sql.Open("pgx", base)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("dd_mig_%d", time.Now().UnixNano())
	if _, err := admin.Exec("CREATE DATABASE " + name); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)")
		admin.Close()
	})
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

func openDB(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// schemaSnapshot describes every table, column, constraint and index in deaddrop,
// apart from the schema_migrations bookkeeping table.
func schemaSnapshot(t *testing.T, db *sql.DB) string {
	t.Helper()
	var b strings.Builder
	rows, err := db.Query(`
SELECT table_name, column_name, data_type, is_nullable, COALESCE(column_default, '')
FROM information_schema.columns
WHERE table_schema = 'deaddrop' AND table_name <> 'schema_migrations'
ORDER BY table_name, ordinal_position`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var a, c, d, e, f string
		if err := rows.Scan(&a, &c, &d, &e, &f); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "col %s.%s %s null=%s default=%s\n", a, c, d, e, f)
	}
	rows.Close()
	rows, err = db.Query(`
SELECT conrelid::regclass::text, conname, pg_get_constraintdef(oid)
FROM pg_constraint WHERE connamespace = 'deaddrop'::regnamespace
  AND conrelid NOT IN (SELECT oid FROM pg_class WHERE relname = 'schema_migrations' AND relnamespace = 'deaddrop'::regnamespace)
ORDER BY 1, 2`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var a, c, d string
		if err := rows.Scan(&a, &c, &d); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "con %s %s %s\n", a, c, d)
	}
	rows.Close()
	rows, err = db.Query(`
SELECT indexname, indexdef FROM pg_indexes
WHERE schemaname = 'deaddrop' AND tablename <> 'schema_migrations'
ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var a, c string
		if err := rows.Scan(&a, &c); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "idx %s %s\n", a, c)
	}
	rows.Close()
	return b.String()
}

func dataSnapshot(t *testing.T, db *sql.DB) string {
	t.Helper()
	var b strings.Builder
	rows, err := db.Query(`SELECT id, blob, created_at, expires_at, burn, size, fmt_version FROM deaddrop.secrets ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		var blob []byte
		var created, expires time.Time
		var burn bool
		var size int64
		var fv int16
		if err := rows.Scan(&id, &blob, &created, &expires, &burn, &size, &fv); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "secret %s %x %s %s %v %d %d\n", id, blob, created.UTC().Format(time.RFC3339Nano), expires.UTC().Format(time.RFC3339Nano), burn, size, fv)
	}
	rows.Close()
	rows, err = db.Query(`SELECT name, value FROM deaddrop.stats ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var n string
		var v int64
		if err := rows.Scan(&n, &v); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "stat %s %d\n", n, v)
	}
	rows.Close()
	return b.String()
}

func appliedMigrations(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT version, name FROM deaddrop.schema_migrations ORDER BY version`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v int64
		var n string
		if err := rows.Scan(&v, &n); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%d %s", v, n))
	}
	return out
}

func TestMigrateFreshDatabase(t *testing.T) {
	dsn := freshDatabase(t)
	db := openDB(t, dsn)

	// Reference: what the old inline code creates on a fresh database.
	refDSN := freshDatabase(t)
	ref := openDB(t, refDSN)
	if _, err := ref.Exec(legacySchema); err != nil {
		t.Fatal(err)
	}

	s, err := OpenPostgres(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	got, want := schemaSnapshot(t, db), schemaSnapshot(t, ref)
	if got != want {
		t.Fatalf("fresh schema differs from old inline schema\n got:\n%s\nwant:\n%s", got, want)
	}
	if m := appliedMigrations(t, db); len(m) != 1 || m[0] != "1 000001_init.up.sql" {
		t.Fatalf("schema_migrations = %v", m)
	}

	// Round trip through the store.
	ctx := context.Background()
	blob := []byte("ciphertext")
	meta := Meta{ID: "freshfreshfreshfreshfr", CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().UTC().Add(time.Hour), FormatVersion: 1}
	if err := s.Create(ctx, meta, blob); err != nil {
		t.Fatal(err)
	}
	rec, err := s.Take(ctx, meta.ID)
	if err != nil || !bytes.Equal(rec.Blob, blob) {
		t.Fatalf("take: %v %q", err, rec.Blob)
	}

	// Running again is a no-op.
	before := appliedMigrations(t, db)
	if _, err := migratePostgres(ctx, db); err != nil {
		t.Fatal(err)
	}
	if after := appliedMigrations(t, db); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatalf("rerun changed schema_migrations: %v -> %v", before, after)
	}
	t.Logf("fresh schema:\n%s", got)
}

func TestMigrateExistingDatabaseKeepsData(t *testing.T) {
	dsn := freshDatabase(t)
	db := openDB(t, dsn)
	if _, err := db.Exec(legacySchema); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := db.Exec(`
INSERT INTO deaddrop.secrets (id, blob, created_at, expires_at, burn, size, fmt_version) VALUES
  ('aaaaaaaaaaaaaaaaaaaaaa', '\x0102030405', $1, $2, true, 5, 1),
  ('bbbbbbbbbbbbbbbbbbbbbb', '\xdeadbeef', $1, $2, false, 4, 1),
  ('cccccccccccccccccccccc', '\x', $1, $1, false, 0, 1)`,
		now, now.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO deaddrop.stats (name, value) VALUES ('created', 3), ('burned', 1), ('expired', 7), ('passphrase', 2)`); err != nil {
		t.Fatal(err)
	}
	schemaBefore, dataBefore := schemaSnapshot(t, db), dataSnapshot(t, db)

	s, err := OpenPostgres(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if schemaAfter := schemaSnapshot(t, db); schemaAfter != schemaBefore {
		t.Fatalf("schema changed on upgrade\nbefore:\n%s\nafter:\n%s", schemaBefore, schemaAfter)
	}
	if dataAfter := dataSnapshot(t, db); dataAfter != dataBefore {
		t.Fatalf("data changed on upgrade\nbefore:\n%s\nafter:\n%s", dataBefore, dataAfter)
	}
	if m := appliedMigrations(t, db); len(m) != 1 || m[0] != "1 000001_init.up.sql" {
		t.Fatalf("schema_migrations = %v", m)
	}
	rec, err := s.Get(context.Background(), "bbbbbbbbbbbbbbbbbbbbbb")
	if err != nil || !bytes.Equal(rec.Blob, []byte{0xde, 0xad, 0xbe, 0xef}) {
		t.Fatalf("get existing row: %v %x", err, rec.Blob)
	}
	t.Logf("data before and after upgrade:\n%s", dataBefore)
}

func TestMigrateConcurrentReplicas(t *testing.T) {
	dsn := freshDatabase(t)
	const n = 6
	var wg sync.WaitGroup
	errs := make([]error, n)
	stores := make([]*Postgres, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			stores[i], errs[i] = OpenPostgres(context.Background(), dsn)
		}(i)
	}
	wg.Wait()
	for i := range errs {
		if errs[i] != nil {
			t.Fatalf("replica %d: %v", i, errs[i])
		}
		stores[i].Close()
	}
	db := openDB(t, dsn)
	if m := appliedMigrations(t, db); len(m) != 1 || m[0] != "1 000001_init.up.sql" {
		t.Fatalf("schema_migrations = %v", m)
	}
	var locks int
	if err := db.QueryRow(`SELECT count(*) FROM pg_locks WHERE locktype = 'advisory'`).Scan(&locks); err != nil {
		t.Fatal(err)
	}
	if locks != 0 {
		t.Fatalf("%d advisory locks left behind", locks)
	}
}
