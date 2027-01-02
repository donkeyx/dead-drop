package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/donkeyx/dead-drop/blob"
	"github.com/donkeyx/dead-drop/internal/config"
	"github.com/donkeyx/dead-drop/store"
)

func hardenedServer(t *testing.T, mod func(*config.Config)) (*Server, store.Store) {
	t.Helper()
	st, err := store.OpenSQLite(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := config.Config{
		MaxBytes: 4 << 20, DefaultTTL: time.Hour, MaxTTL: 24 * time.Hour, MinTTL: time.Minute,
		CreatePerIP: 1000, CreateWindow: time.Hour, GetPerIP: 1000, GetWindow: time.Hour,
	}
	if mod != nil {
		mod(&cfg)
	}
	return New(cfg, st, nil), st
}

// sealSized seals n bytes of plaintext (the package is a bit bigger).
func sealSized(t *testing.T, n int) []byte {
	t.Helper()
	mk, err := blob.GenerateMasterKey()
	if err != nil {
		t.Fatal(err)
	}
	pkg, err := blob.Seal(make([]byte, n), mk, blob.SealOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return pkg
}

func postDrop(h http.Handler, pkg []byte, remote string, burn string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/secrets", bytes.NewReader(pkg))
	req.Header.Set("Content-Type", "application/octet-stream")
	if burn != "" {
		req.Header.Set("X-Seal-Burn", burn)
	}
	if remote != "" {
		req.RemoteAddr = remote
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func TestTotalStorageCap(t *testing.T) {
	srv, _ := hardenedServer(t, func(c *config.Config) { c.MaxTotalBytes = 2500 })
	h := srv.Handler()
	if rr := postDrop(h, sealSized(t, 1000), "", ""); rr.Code != http.StatusCreated {
		t.Fatalf("first %d %s", rr.Code, rr.Body.String())
	}
	if rr := postDrop(h, sealSized(t, 1000), "", ""); rr.Code != http.StatusCreated {
		t.Fatalf("second %d %s", rr.Code, rr.Body.String())
	}
	rr := postDrop(h, sealSized(t, 1000), "", "")
	if rr.Code != http.StatusInsufficientStorage {
		t.Fatalf("over cap %d %s", rr.Code, rr.Body.String())
	}
	var e errBody
	_ = json.Unmarshal(rr.Body.Bytes(), &e)
	if e.Error != "capacity" {
		t.Fatalf("error code %q", e.Error)
	}
}

func TestPerClientByteBudget(t *testing.T) {
	srv, _ := hardenedServer(t, func(c *config.Config) { c.CreateBytesPerIP = 2500 })
	h := srv.Handler()
	for i := 0; i < 2; i++ {
		if rr := postDrop(h, sealSized(t, 1000), "192.0.2.1:1000", ""); rr.Code != http.StatusCreated {
			t.Fatalf("create %d: %d", i, rr.Code)
		}
	}
	rr := postDrop(h, sealSized(t, 1000), "192.0.2.1:1000", "")
	if rr.Code != http.StatusTooManyRequests || rr.Header().Get("Retry-After") == "" {
		t.Fatalf("over budget %d %s", rr.Code, rr.Body.String())
	}
	// another client has its own budget
	if rr := postDrop(h, sealSized(t, 1000), "192.0.2.2:1000", ""); rr.Code != http.StatusCreated {
		t.Fatalf("other client %d", rr.Code)
	}
}

func TestIPv6ClientsShareTheirSlash64(t *testing.T) {
	srv, _ := hardenedServer(t, func(c *config.Config) { c.GetPerIP = 2 })
	h := srv.Handler()
	get := func(remote string) int {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/secrets/AbCdEfGhIjKlMnOpQrStUv", nil)
		req.RemoteAddr = remote
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr.Code
	}
	get("[2001:db8:1:2::1]:1")
	get("[2001:db8:1:2::2]:1")
	if code := get("[2001:db8:1:2:ffff::9]:1"); code != http.StatusTooManyRequests {
		t.Fatalf("third address in the same /64 got %d", code)
	}
	if code := get("[2001:db8:1:3::1]:1"); code == http.StatusTooManyRequests {
		t.Fatal("other /64 was limited")
	}
}

func TestLargeReadsWaitForASlot(t *testing.T) {
	old := largeWait
	largeWait = 50 * time.Millisecond
	t.Cleanup(func() { largeWait = old })
	srv, _ := hardenedServer(t, func(c *config.Config) { c.LargeTransfers = 1 })
	h := srv.Handler()

	big := postDrop(h, sealSized(t, 2<<20), "", "0")
	small := postDrop(h, sealSized(t, 10), "", "0")
	var bigID, smallID createResp
	_ = json.Unmarshal(big.Body.Bytes(), &bigID)
	_ = json.Unmarshal(small.Body.Bytes(), &smallID)
	if bigID.ID == "" || smallID.ID == "" {
		t.Fatalf("create failed: %s / %s", big.Body.String(), small.Body.String())
	}

	// take the only slot, as if another big read were in flight
	srv.large <- struct{}{}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/secrets/"+bigID.ID, nil))
	if rr.Code != http.StatusServiceUnavailable || rr.Header().Get("Retry-After") == "" {
		t.Fatalf("big read while busy: %d", rr.Code)
	}
	// small drops never wait
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/secrets/"+smallID.ID, nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("small read while busy: %d", rr.Code)
	}
	// big creates wait too
	if rr := postDrop(h, sealSized(t, 2<<20), "", ""); rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("big create while busy: %d", rr.Code)
	}
	<-srv.large
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/secrets/"+bigID.ID+"?alt=json", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("big read after release: %d", rr.Code)
	}
	if len(srv.large) != 0 {
		t.Fatal("slot not released after the read")
	}
}

func TestAltJSONStreamsSameShape(t *testing.T) {
	srv, _ := hardenedServer(t, nil)
	h := srv.Handler()
	pkg := sealSized(t, 5000)
	rr := postDrop(h, pkg, "", "1")
	var cr createResp
	_ = json.Unmarshal(rr.Body.Bytes(), &cr)
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/secrets/"+cr.ID+"?alt=json", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("get %d", rr.Code)
	}
	if ct := rr.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Fatalf("content-type %q", ct)
	}
	var got struct {
		Blob          string `json:"blob"`
		BurnAfterRead bool   `json:"burn_after_read"`
		ExpiresAt     string `json:"expires_at"`
		Size          int    `json:"size"`
	}
	dec := json.NewDecoder(rr.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&got); err != nil {
		t.Fatal(err)
	}
	b, err := base64.RawURLEncoding.DecodeString(got.Blob)
	if err != nil || !bytes.Equal(b, pkg) {
		t.Fatal("blob mismatch")
	}
	if !got.BurnAfterRead || got.Size != len(pkg) {
		t.Fatalf("fields %+v", got)
	}
	if _, err := time.Parse(time.RFC3339, got.ExpiresAt); err != nil {
		t.Fatalf("expires_at %q", got.ExpiresAt)
	}
}

func TestInvalidIDIsNotFound(t *testing.T) {
	srv, _ := hardenedServer(t, nil)
	for _, p := range []string{"/api/v1/secrets/ab%2F..%2F..%2Fx", "/api/v1/secrets/%2E%2E", "/api/v1/secrets/a.b"} {
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, p, nil))
		if rr.Code != http.StatusNotFound {
			t.Errorf("%s = %d", p, rr.Code)
		}
	}
}

func TestClientIPFromRight(t *testing.T) {
	cfg := config.Config{TrustProxy: true, TrustedProxies: []string{"10.0.0.0/8", "173.245.48.0/20"}}
	cases := []struct {
		name, remote, xff, want string
	}{
		{"client spoofs left entry", "10.1.2.3:80", "6.6.6.6, 198.51.100.7", "198.51.100.7"},
		{"chain of trusted proxies", "10.1.2.3:80", "198.51.100.7, 173.245.48.5, 10.9.9.9", "198.51.100.7"},
		{"only trusted entries", "10.1.2.3:80", "10.2.2.2", "10.2.2.2"},
		{"junk in the chain stops", "10.1.2.3:80", "198.51.100.7, nope", "10.1.2.3"},
		{"untrusted peer ignores header", "192.0.2.9:80", "198.51.100.7", "192.0.2.9"},
		{"no header", "10.1.2.3:80", "", "10.1.2.3"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.RemoteAddr = c.remote
			if c.xff != "" {
				r.Header.Set("X-Forwarded-For", c.xff)
			}
			if got := clientIP(r, cfg); got != c.want {
				t.Fatalf("got %q want %q", got, c.want)
			}
		})
	}
	// two X-Forwarded-For header lines count as one list
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "10.1.2.3:80"
	r.Header.Add("X-Forwarded-For", "6.6.6.6")
	r.Header.Add("X-Forwarded-For", "198.51.100.7")
	if got := clientIP(r, cfg); got != "198.51.100.7" {
		t.Fatalf("multi header got %q", got)
	}
}

type countingStatsStore struct {
	store.Store
	stats atomic.Int32
}

func (c *countingStatsStore) Stats(ctx context.Context) (store.Counters, error) {
	c.stats.Add(1)
	return c.Store.Stats(ctx)
}

func TestStatsAreCached(t *testing.T) {
	_, inner := hardenedServer(t, nil)
	spy := &countingStatsStore{Store: inner}
	srv := New(config.Config{
		MaxBytes: 1 << 20, DefaultTTL: time.Hour, MaxTTL: 24 * time.Hour, MinTTL: time.Minute,
		CreatePerIP: 100, CreateWindow: time.Hour, GetPerIP: 100, GetWindow: time.Hour,
	}, spy, nil)
	h := srv.Handler()
	for i := 0; i < 20; i++ {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/stats", nil))
		if rr.Code != http.StatusOK {
			t.Fatalf("stats %d", rr.Code)
		}
	}
	if n := spy.stats.Load(); n != 1 {
		t.Fatalf("store Stats called %d times for 20 requests", n)
	}
}

func TestSmokeBypassNeedsExactValue(t *testing.T) {
	srv, _ := hardenedServer(t, func(c *config.Config) { c.SmokeBypass = "s3cret-value" })
	for hdr, want := range map[string]bool{"s3cret-value": true, "s3cret-valu": false, "s3cret-value2": false, "": false} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		if hdr != "" {
			r.Header.Set("x-dead-drop-smoke", hdr)
		}
		if got := srv.smokeBypassed(r); got != want {
			t.Errorf("header %q: got %v", hdr, got)
		}
	}
}
