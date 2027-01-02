package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestValidID(t *testing.T) {
	for _, id := range []string{"a", "AbCdEfGhIjKlMnOpQrStUv", "a-b_c", string(make([]byte, 0)) + "x"} {
		if !ValidID(id) {
			t.Errorf("ValidID(%q)=false", id)
		}
	}
	long := make([]byte, 65)
	for i := range long {
		long[i] = 'a'
	}
	for _, id := range []string{"", "../x", "a/b", "a.b", "..", "a b", "a%2Fb", string(long)} {
		if ValidID(id) {
			t.Errorf("ValidID(%q)=true", id)
		}
	}
}

// storesUnderTest opens fs and sqlite, plus postgres when the test db is set.
func storesUnderTest(t *testing.T) map[string]Store {
	t.Helper()
	out := map[string]Store{}
	fs, err := OpenFS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fs.Close() })
	out["fs"] = fs
	sq, err := OpenSQLite(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sq.Close() })
	out["sqlite"] = sq
	if dsn := os.Getenv("DEADDROP_TEST_DATABASE_URL"); dsn != "" {
		pg, err := OpenPostgres(context.Background(), dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = pg.Close() })
		if _, err := pg.db.Exec(`TRUNCATE deaddrop.secrets, deaddrop.stats`); err != nil {
			t.Fatal(err)
		}
		out["postgres"] = pg
	}
	return out
}

func TestInvalidIDsAreNotFound(t *testing.T) {
	ctx := context.Background()
	for name, s := range storesUnderTest(t) {
		t.Run(name, func(t *testing.T) {
			for _, id := range []string{"../meta/ab/x", "ab/../../stats", ".."} {
				if _, err := s.Take(ctx, id); !errors.Is(err, ErrNotFound) {
					t.Errorf("Take(%q) err=%v", id, err)
				}
				if _, err := s.Get(ctx, id); !errors.Is(err, ErrNotFound) {
					t.Errorf("Get(%q) err=%v", id, err)
				}
				if _, err := s.Size(ctx, id); !errors.Is(err, ErrNotFound) {
					t.Errorf("Size(%q) err=%v", id, err)
				}
			}
			meta := Meta{ID: "../x", CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().UTC().Add(time.Hour), FormatVersion: 1}
			if err := s.Create(ctx, meta, []byte("x")); !errors.Is(err, ErrInvalidID) {
				t.Errorf("Create bad id err=%v", err)
			}
		})
	}
}

// An fs store must not read meta files outside its layout through the id.
func TestFSTraversalIDDoesNotReadOutside(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenFS(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// stats.json sits in the root; a traversal id used to resolve to it
	if err := os.WriteFile(filepath.Join(dir, "stats.seal"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Take(context.Background(), "xx/../../stats"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err=%v", err)
	}
}

func TestUsageAndSize(t *testing.T) {
	ctx := context.Background()
	for name, s := range storesUnderTest(t) {
		t.Run(name, func(t *testing.T) {
			now := time.Now().UTC()
			live := Meta{ID: "liveDrop000000000000001", CreatedAt: now, ExpiresAt: now.Add(time.Hour), FormatVersion: 1}
			if err := s.Create(ctx, live, make([]byte, 300)); err != nil {
				t.Fatal(err)
			}
			old := Meta{ID: "oldDrop0000000000000001", CreatedAt: now.Add(-2 * time.Hour), ExpiresAt: now.Add(-time.Hour), FormatVersion: 1}
			if err := s.Create(ctx, old, make([]byte, 1000)); err != nil {
				t.Fatal(err)
			}
			used, err := s.Usage(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if used != 300 {
				t.Fatalf("usage=%d, want 300 (expired drops don't count)", used)
			}
			n, err := s.Size(ctx, live.ID)
			if err != nil || n != 300 {
				t.Fatalf("size=%d err=%v", n, err)
			}
			if _, err := s.Size(ctx, "missingDrop00000000001"); !errors.Is(err, ErrNotFound) {
				t.Fatalf("missing size err=%v", err)
			}
			// Size must not consume a burn drop
			rec, err := s.Take(ctx, live.ID)
			if err != nil || len(rec.Blob) != 300 {
				t.Fatalf("take after size: %v", err)
			}
		})
	}
}
