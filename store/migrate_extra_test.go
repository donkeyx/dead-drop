package store

import (
	"context"
	"testing"
	"testing/fstest"
	"time"
)

func TestNoTxMarker(t *testing.T) {
	cases := map[string]bool{
		"-- why\n-- dead-drop:no-transaction\nCREATE INDEX CONCURRENTLY x ON y (z);": true,
		"-- dead-drop:no-transaction\nCREATE INDEX CONCURRENTLY x ON y (z);":         true,
		"-- why\nCREATE TABLE x (y int);":                                            false,
		"CREATE TABLE x (y int);\n-- dead-drop:no-transaction":                       false,
	}
	for body, want := range cases {
		if got := hasNoTxMarker(body); got != want {
			t.Errorf("hasNoTxMarker(%q) = %v, want %v", body, got, want)
		}
	}
}

func TestLoadMigrationsRejectsBadOrder(t *testing.T) {
	fsys := fstest.MapFS{
		"migrations/000001_a.up.sql": {Data: []byte("SELECT 1;")},
		"migrations/000001_b.up.sql": {Data: []byte("SELECT 1;")},
	}
	if _, err := loadMigrationsFS(fsys); err == nil {
		t.Fatal("duplicate versions should fail")
	}
}

func TestSchemaVersionAndNoMigrateOpen(t *testing.T) {
	dsn := freshDatabase(t)
	db := openDB(t, dsn)
	ctx := context.Background()
	required, err := RequiredSchemaVersion()
	if err != nil || required != 1 {
		t.Fatalf("required = %d, %v", required, err)
	}

	// Prod-style open on the old inline schema: nothing gets migrated.
	if _, err := db.Exec(legacySchema); err != nil {
		t.Fatal(err)
	}
	s, err := OpenPostgresNoMigrate(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if v, err := s.SchemaVersion(ctx); err != nil || v != 0 {
		t.Fatalf("before migrate: version %d, %v (want 0)", v, err)
	}

	// The migrate command's path baselines it.
	ran, err := MigratePostgres(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	if len(ran) != 1 || ran[0] != "000001_init.up.sql" {
		t.Fatalf("ran = %v", ran)
	}
	if v, err := s.SchemaVersion(ctx); err != nil || v != required {
		t.Fatalf("after migrate: version %d, %v (want %d)", v, err, required)
	}
	ran, err = MigratePostgres(ctx, dsn)
	if err != nil || len(ran) != 0 {
		t.Fatalf("second run: ran %v, %v", ran, err)
	}

	var locks int
	if err := db.QueryRow("SELECT count(*) FROM pg_locks WHERE locktype = 'advisory'").Scan(&locks); err != nil {
		t.Fatal(err)
	}
	if locks != 0 {
		t.Fatalf("%d advisory locks left behind", locks)
	}
}

func TestMigrateLockTimeout(t *testing.T) {
	dsn := freshDatabase(t)
	db := openDB(t, dsn)
	ctx := context.Background()
	if _, err := db.Exec(legacySchema); err != nil {
		t.Fatal(err)
	}
	// Hold a lock that CREATE INDEX IF NOT EXISTS / table DDL in 000001 needs...
	// 000001 only does IF NOT EXISTS, which still takes locks on existing tables.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec("LOCK TABLE deaddrop.secrets IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}

	t.Setenv("DEADDROP_MIGRATION_LOCK_TIMEOUT", "500ms")
	start := time.Now()
	_, err = MigratePostgres(ctx, dsn)
	if err == nil {
		t.Fatal("migrate should fail while the table is locked")
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("lock_timeout not honoured, waited %s", took)
	}
	t.Logf("migrate failed as expected after %s: %v", time.Since(start).Round(time.Millisecond), err)
	if m := appliedMigrations(t, db); len(m) != 0 {
		t.Fatalf("failed migration recorded: %v", m)
	}
}

func TestApplyNoTxMigrationConcurrentIndex(t *testing.T) {
	dsn := freshDatabase(t)
	db := openDB(t, dsn)
	ctx := context.Background()
	if _, err := MigratePostgres(ctx, dsn); err != nil {
		t.Fatal(err)
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	m := migration{version: 2, name: "000002_test.up.sql", noTx: true,
		sql: "-- test\n-- dead-drop:no-transaction\nCREATE INDEX CONCURRENTLY secrets_burn_idx ON deaddrop.secrets (burn);"}
	if !hasNoTxMarker(m.sql) {
		t.Fatal("marker not detected")
	}
	if err := applyMigration(ctx, conn, m); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow("SELECT count(*) FROM pg_indexes WHERE schemaname = 'deaddrop' AND indexname = 'secrets_burn_idx'").Scan(&n); err != nil || n != 1 {
		t.Fatalf("index count %d, %v", n, err)
	}
	if got := appliedMigrations(t, db); len(got) != 2 || got[1] != "2 000002_test.up.sql" {
		t.Fatalf("schema_migrations = %v", got)
	}

	// Same statement inside a transaction must fail, which is why the marker exists.
	bad := migration{version: 3, name: "000003_test.up.sql",
		sql: "CREATE INDEX CONCURRENTLY secrets_size_idx ON deaddrop.secrets (size);"}
	if err := applyMigration(ctx, conn, bad); err == nil {
		t.Fatal("CREATE INDEX CONCURRENTLY inside a transaction should fail")
	}
}
