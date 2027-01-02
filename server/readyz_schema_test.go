package server

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/donkeyx/dead-drop/internal/config"
	"github.com/donkeyx/dead-drop/store"
)

// With auto-migrate off (prod), /readyz fails until "dead-drop migrate" has run.
func TestReadyzSchemaVersion(t *testing.T) {
	dsn := os.Getenv("DEADDROP_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set DEADDROP_TEST_DATABASE_URL to run postgres integration tests")
	}
	ctx := context.Background()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("DROP SCHEMA IF EXISTS deaddrop CASCADE"); err != nil {
		t.Fatal(err)
	}
	st, err := store.OpenPostgresNoMigrate(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	h := New(config.Config{}, st, nil).Handler()
	ready := func() int {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		return rr.Code
	}
	if code := ready(); code != http.StatusServiceUnavailable {
		t.Fatalf("before migrate: readyz %d, want 503", code)
	}
	if _, err := store.MigratePostgres(ctx, dsn); err != nil {
		t.Fatal(err)
	}
	if code := ready(); code != http.StatusOK {
		t.Fatalf("after migrate: readyz %d, want 200", code)
	}
}
