package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSearchFiles(t *testing.T) {
	srv, _ := testServer(t)
	h := srv.Handler()
	get := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = "drop.donkeyx.dev"
		req.Header.Set("X-Forwarded-Proto", "https")
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr
	}

	home := get("/")
	for _, want := range []string{
		"<title>dead-drop: one-time encrypted links for secrets and files</title>",
		`<link rel="canonical" href="https://drop.donkeyx.dev/">`,
		`property="og:image"`,
		`"@type":"FAQPage"`,
	} {
		if !strings.Contains(home.Body.String(), want) {
			t.Errorf("home missing %s", want)
		}
	}
	if home.Header().Get("X-Robots-Tag") != "" {
		t.Error("home should be indexable")
	}

	robots := get("/robots.txt")
	for _, want := range []string{"Content-Signal: search=yes, ai-input=yes, ai-train=yes", "Disallow: /s/", "Disallow: /api/", "Sitemap: https://drop.donkeyx.dev/sitemap.xml", "User-agent: GPTBot", "User-agent: OAI-SearchBot"} {
		if !strings.Contains(robots.Body.String(), want) {
			t.Errorf("robots.txt missing %q", want)
		}
	}
	if sm := get("/sitemap.xml"); sm.Code != 200 || !strings.Contains(sm.Body.String(), "<loc>https://drop.donkeyx.dev/about</loc>") || strings.Contains(sm.Body.String(), "/s/") {
		t.Errorf("sitemap: %d %s", sm.Code, sm.Body.String())
	}
	if l := get("/llms.txt"); l.Code != 200 || !strings.Contains(l.Body.String(), "https://drop.donkeyx.dev/about") {
		t.Errorf("llms.txt: %d", l.Code)
	}
	if k := get("/" + indexNowKey + ".txt"); k.Code != 200 || strings.TrimSpace(k.Body.String()) != indexNowKey {
		t.Errorf("indexnow key: %d %q", k.Code, k.Body.String())
	}
}

// Opening a drop link (what a link preview bot or crawler does) must not burn it.
func TestDropPageDoesNotBurn(t *testing.T) {
	srv, _ := testServer(t)
	h := srv.Handler()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/secrets", bytes.NewReader(sealBlob(t)))
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("X-Seal-TTL", "1h")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rr.Code, rr.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("create body: %s", rr.Body.String())
	}

	for i := 0; i < 3; i++ {
		page := httptest.NewRecorder()
		h.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/s/"+created.ID, nil))
		if page.Code != 200 {
			t.Fatalf("drop page: %d", page.Code)
		}
		if page.Header().Get("X-Robots-Tag") != "noindex, nofollow" || !strings.Contains(page.Body.String(), `<meta name="robots" content="noindex, nofollow">`) {
			t.Fatal("drop page should be noindex")
		}
	}
	got := httptest.NewRecorder()
	h.ServeHTTP(got, httptest.NewRequest(http.MethodGet, "/api/v1/secrets/"+created.ID, nil))
	if got.Code != 200 {
		t.Fatalf("drop gone after viewing the page: %d", got.Code)
	}
	if got.Header().Get("X-Robots-Tag") != "noindex, nofollow" {
		t.Error("api download should be noindex")
	}
	again := httptest.NewRecorder()
	h.ServeHTTP(again, httptest.NewRequest(http.MethodGet, "/api/v1/secrets/"+created.ID, nil))
	if again.Code != http.StatusNotFound {
		t.Fatalf("burn-after-read download should consume the drop, second download: %d", again.Code)
	}
}
