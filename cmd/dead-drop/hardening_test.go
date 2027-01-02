package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteOutputIsPrivate(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "out.txt")
	// an existing world-readable file must end up 0600 too
	if err := os.WriteFile(p, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeOutput(p, []byte("secret")); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, want 0600", fi.Mode().Perm())
	}
	b, _ := os.ReadFile(p)
	if string(b) != "secret" {
		t.Fatalf("content %q", b)
	}
	p2 := filepath.Join(dir, "new.txt")
	if err := writeOutput(p2, []byte("x")); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(p2); fi.Mode().Perm() != 0o600 {
		t.Fatalf("new file mode %v", fi.Mode().Perm())
	}
}

// A server that returns a dodgy "path" must not be able to move the link.
func TestCLIPutIgnoresServerPath(t *testing.T) {
	bin := buildCLI(t)
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"AbCdEfGhIjKlMnOpQrStUv","path":".evil.example/s/x"}`))
	}))
	t.Cleanup(fake.Close)
	in := filepath.Join(t.TempDir(), "s.txt")
	mustWrite(t, in, []byte("hello"))

	out, err := exec.Command(bin, "put", "-server", fake.URL, "-in", in).Output()
	if err != nil {
		t.Fatalf("put: %v", err)
	}
	link := strings.TrimSpace(string(out))
	if !strings.HasPrefix(link, fake.URL+"/s/AbCdEfGhIjKlMnOpQrStUv#") {
		t.Fatalf("link %q", link)
	}
	if strings.Contains(link, "evil") {
		t.Fatalf("link followed the server path: %q", link)
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"../../x"}`))
	}))
	t.Cleanup(bad.Close)
	cmd := exec.Command(bin, "put", "-server", bad.URL, "-in", in)
	if out, err := cmd.Output(); err == nil {
		t.Fatalf("put accepted an invalid id, printed %q", out)
	}
}
