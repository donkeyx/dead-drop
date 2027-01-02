// Package server implements the dead-drop HTTP API (no UI).
package server

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/donkeyx/dead-drop/blob"
	"github.com/donkeyx/dead-drop/internal/config"
	"github.com/donkeyx/dead-drop/internal/observe"
	"github.com/donkeyx/dead-drop/internal/ratelimit"
	"github.com/donkeyx/dead-drop/internal/turnstile"
	"github.com/donkeyx/dead-drop/internal/version"
	"github.com/donkeyx/dead-drop/store"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

// Server is the HTTP API.

// schemaVersioner is implemented by stores that track a schema version (Postgres).
type schemaVersioner interface {
	SchemaVersion(ctx context.Context) (int64, error)
}

type Server struct {
	cfg    config.Config
	st     store.Store
	log    *slog.Logger
	create *ratelimit.Limiter
	get    *ratelimit.Limiter
	// createBytes is the per-client byte budget for creates.
	createBytes *ratelimit.Limiter
	// large holds one slot per read or create of a big blob in flight
	// (nil = no limit). A max-size drop is held in memory a few times over
	// while it is read from the store and written out.
	large chan struct{}

	statsMu   sync.Mutex
	statsAt   time.Time
	statsVal  store.Counters
	turnstile *turnstile.Client
	ui        *template.Template
	about     *template.Template
}

// New wires handlers over an open store.
func New(cfg config.Config, st store.Store, log *slog.Logger) *Server {
	if log == nil {
		log = slog.Default()
	}
	var ts *turnstile.Client
	if cfg.TurnstileSecret != "" {
		ts = &turnstile.Client{Secret: cfg.TurnstileSecret, VerifyURL: cfg.TurnstileVerifyURL}
	}
	return &Server{
		cfg:       cfg,
		st:        st,
		log:       log,
		create:    ratelimit.New(cfg.CreatePerIP, cfg.CreateWindow),
		get:       ratelimit.New(cfg.GetPerIP, cfg.GetWindow),
		turnstile: ts,
		createBytes: func() *ratelimit.Limiter {
			if cfg.CreateBytesPerIP <= 0 {
				return nil
			}
			return ratelimit.NewBudget(cfg.CreateBytesPerIP, cfg.CreateWindow)
		}(),
		large: func() chan struct{} {
			if cfg.LargeTransfers <= 0 {
				return nil
			}
			return make(chan struct{}, cfg.LargeTransfers)
		}(),
		ui:    template.Must(template.New("ui").Parse(uiShell)),
		about: template.Must(template.New("about").Parse(aboutPage)),
	}
}

// Handler returns the root mux.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", s.handleHome)
	mux.HandleFunc("GET /s/{id}", s.handleReveal)
	mux.HandleFunc("GET /about", s.handleAbout)
	mux.HandleFunc("GET /robots.txt", s.handleRobots)
	mux.HandleFunc("GET /sitemap.xml", s.handleSitemap)
	mux.HandleFunc("GET /llms.txt", s.handleLLMS)
	mux.HandleFunc("GET /"+indexNowKey+".txt", s.handleIndexNowKey)
	mux.Handle("GET /static/", http.StripPrefix("/static/", staticFiles(http.Dir(s.cfg.StaticDir))))
	mux.HandleFunc("GET /favicon.ico", s.handleFavicon)
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /startupz", s.handleStartupz)
	mux.HandleFunc("GET /readyz", s.handleReadyz)
	mux.HandleFunc("GET /api/v1/stats", s.handleStats)
	mux.HandleFunc("POST /api/v1/secrets", s.handleCreate)
	mux.HandleFunc("GET /api/v1/secrets/{id}", s.handleGet)
	h := s.middleware(mux)
	h = observe.HTTP(h)
	if observe.Tracing() {
		h = otelhttp.NewHandler(h, "dead-drop",
			otelhttp.WithFilter(func(r *http.Request) bool {
				switch r.URL.Path {
				case "/healthz", "/readyz", "/startupz":
					return false
				default:
					return true
				}
			}),
			otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string {
				return r.Method + " " + observe.Route(r)
			}),
		)
	}
	return h
}

func (s *Server) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// No CORS by design.
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", s.contentSecurityPolicy())
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		w.Header().Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleHome(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	s.writeShell(w, r)
}

func (s *Server) handleReveal(w http.ResponseWriter, r *http.Request) {
	s.writeShell(w, r)
}

func (s *Server) handleAbout(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = s.about.Execute(w, struct {
		Version string
		SiteURL string
	}{Version: version.String(), SiteURL: siteURL(r)})
}

func (s *Server) handleFavicon(w http.ResponseWriter, r *http.Request) {
	if s.cfg.StaticDir == "" {
		http.NotFound(w, r)
		return
	}
	http.ServeFile(w, r, filepath.Join(s.cfg.StaticDir, "favicon.ico"))
}

func staticFiles(root http.FileSystem) http.Handler {
	fs := http.FileServer(root)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fs.ServeHTTP(&staticCacheWriter{ResponseWriter: w}, r)
	})
}

// staticCacheWriter caches successful assets briefly and never caches 404s.
type staticCacheWriter struct {
	http.ResponseWriter
	wrote bool
}

func (w *staticCacheWriter) WriteHeader(code int) {
	if !w.wrote {
		if code == http.StatusOK {
			w.Header().Set("Cache-Control", "public, max-age=300")
		} else {
			w.Header().Set("Cache-Control", "no-store")
		}
		w.wrote = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *staticCacheWriter) Write(p []byte) (int, error) {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

func (s *Server) contentSecurityPolicy() string {
	script := "script-src 'self' 'wasm-unsafe-eval'"
	connect := "connect-src 'self'"
	frame := "frame-src 'none'"
	if s.cfg.TurnstileSiteKey != "" {
		script += " https://challenges.cloudflare.com"
		connect += " https://challenges.cloudflare.com"
		frame = "frame-src https://challenges.cloudflare.com"
	}
	return "default-src 'self'; " + script + "; style-src 'self' 'unsafe-inline'; img-src 'self' data:; " +
		connect + "; " + frame + "; base-uri 'self'; form-action 'self'; frame-ancestors 'none'; object-src 'none'"
}

const (
	homeTitle       = "dead-drop: one-time encrypted links for secrets and files"
	homeDescription = "Share a password securely with a one-time secret link. dead-drop encrypts your secret or small file in your browser, and burn after reading deletes it on the first download."
)

func (s *Server) writeShell(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	key := s.cfg.TurnstileSiteKey
	if s.smokeBypassed(r) {
		key = ""
	}
	// /s/{id} pages are links to someone's drop. Keep them out of search results
	// and link previews. Opening the page does not download the drop; that only
	// happens when the visitor clicks "Open encrypted drop".
	noIndex := strings.HasPrefix(r.URL.Path, "/s/")
	if noIndex {
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	}
	_ = s.ui.Execute(w, struct {
		TurnstileSiteKey string
		Version          string
		Title            string
		Description      string
		SiteURL          string
		NoIndex          bool
		FAQJSON          template.JS
	}{
		TurnstileSiteKey: key,
		Version:          version.String(),
		Title:            homeTitle,
		Description:      homeDescription,
		SiteURL:          siteURL(r),
		NoIndex:          noIndex,
		FAQJSON:          faqJSON,
	})
}

// siteURL is the absolute origin for canonical and preview tags.
func siteURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func (s *Server) handleRobots(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(robotsTxt(siteURL(r), dropDisallow)))
}

func (s *Server) handleSitemap(w http.ResponseWriter, r *http.Request) {
	base := xmlEscape(siteURL(r))
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	_, _ = fmt.Fprintf(w, "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<urlset xmlns=\"http://www.sitemaps.org/schemas/sitemap/0.9\">\n  <url><loc>%s/</loc></url>\n  <url><loc>%s/about</loc></url>\n</urlset>\n", base, base)
}

func (s *Server) handleLLMS(w http.ResponseWriter, r *http.Request) {
	base := siteURL(r)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = fmt.Fprintf(w, llmsTxt, base, base, base, base)
}

// handleIndexNowKey serves the IndexNow key file at /<key>.txt.
func (s *Server) handleIndexNowKey(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(indexNowKey + "\n"))
}

func (s *Server) smokeBypassed(r *http.Request) bool {
	want := s.cfg.SmokeBypass
	if want == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(r.Header.Get("x-dead-drop-smoke")), []byte(want)) == 1
}

func (s *Server) checkCreateProof(r *http.Request, ip string) error {
	if s.turnstile == nil || s.smokeBypassed(r) {
		return nil
	}
	token := r.Header.Get("CF-Turnstile-Response")
	if token == "" {
		token = r.Header.Get("X-Turnstile-Token")
	}
	return s.turnstile.Verify(token, ip)
}

const uiShell = `<!doctype html>
<html lang="en" data-turnstile-sitekey="{{.TurnstileSiteKey}}">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>{{.Title}}</title>
  <meta name="description" content="{{.Description}}">
  {{if .NoIndex}}<meta name="robots" content="noindex, nofollow">
  {{else}}<link rel="canonical" href="{{.SiteURL}}/">
  {{end}}<meta property="og:type" content="website">
  <meta property="og:site_name" content="dead-drop">
  <meta property="og:title" content="{{.Title}}">
  <meta property="og:description" content="{{.Description}}">
  <meta property="og:url" content="{{.SiteURL}}/">
  <meta property="og:image" content="{{.SiteURL}}/static/og.png">
  <meta property="og:image:width" content="1200">
  <meta property="og:image:height" content="630">
  <meta property="og:image:alt" content="dead-drop, share a secret or a small file">
  <meta name="twitter:card" content="summary_large_image">
  <meta name="twitter:title" content="{{.Title}}">
  <meta name="twitter:description" content="{{.Description}}">
  <meta name="twitter:image" content="{{.SiteURL}}/static/og.png">
  {{if not .NoIndex}}<script type="application/ld+json">{{.FAQJSON}}</script>
  {{end}}<link rel="icon" href="/static/favicon.ico?v=1" sizes="any">
  <link rel="icon" type="image/png" href="/static/favicon.png?v=1" sizes="32x32">
  <link rel="apple-touch-icon" href="/static/apple-touch-icon.png?v=1">
  <link rel="stylesheet" href="/static/skin.css?v=14">
  <meta name="htmx-config" content='{"transitions":true}'>
</head>
<body hx-boost="false">
  <div class="hold-lamp" aria-hidden="true"></div>
  <div class="hold-dust" aria-hidden="true"></div>
  <div class="wrap">
    <header class="brand">
      <img src="/static/mark.jpg?v=1" width="88" height="88" alt="">
      <div>
        <h1>dead-drop</h1>
        <p class="tag">One-off shares a password manager can't do. A secret or a small file, then it's gone.</p>
        <span class="org">donkeyx</span>
      </div>
    </header>
    <main>
      <section class="panel" id="create-panel">
        <h2>Leave a drop</h2>
        <form id="create-form" hx-boost="false">
          <label for="secret">Secret</label>
          <div class="input-with-action secret-input">
            <textarea id="secret" class="privacy-mode" autocomplete="off" maxlength="16777216" placeholder="Type a secret message..."></textarea>
            <button class="visibility-toggle" type="button" data-toggle-visibility="secret" aria-label="Show secret" title="Show secret"></button>
          </div>
          <div class="file-pick">
            <span class="file-caption" id="file-caption">Or a small file</span>
            <input id="file" class="visually-hidden" type="file" accept="*/*" aria-labelledby="file-caption">
            <label class="file-btn" for="file">Choose file</label>
          </div>
          <p class="muted"><span class="lock-mark" aria-hidden="true">◆</span> Encrypted in this browser. Never uploaded as plaintext. Maximum 16 MiB.</p>
          <label for="passphrase">Optional passphrase</label>
          <div class="input-with-action">
            <input id="passphrase" type="password" autocomplete="off">
            <button class="visibility-toggle" type="button" data-toggle-visibility="passphrase" aria-label="Show passphrase" title="Show passphrase"></button>
          </div>
          <div class="keep-row">
            <label class="keep-opt" for="burn"><input id="burn" type="checkbox" checked> Burn after first download</label>
            <label class="keep-opt" for="ttl">Delete unused after
              <select id="ttl">
                <option value="1h">1 hour</option>
                <option value="24h" selected>24 hours</option>
                <option value="168h">7 days</option>
              </select>
            </label>
          </div>
          <div id="cf-turnstile" class="turnstile" hidden></div>
          <p class="muted turnstile-note" id="turnstile-note" hidden>Create is checked by Cloudflare. The secret is already encrypted in this browser.</p>
          <button class="primary-action" type="submit">Create encrypted link</button>
        </form>
        <output id="create-result" aria-live="polite"></output>
        <section class="faq muted" aria-labelledby="faq-title">
          <h2 id="faq-title">Questions</h2>
          <h3>Can the operator read my secret?</h3>
          <p>No. It's encrypted in your browser before upload, so the server only ever stores ciphertext. The key sits after the <code>#</code> in the link, and browsers never send that part to the server.</p>
          <h3>How long does a drop last?</h3>
          <p>You pick 1 hour, 24 hours (the default) or 7 days. Unused drops are deleted after that.</p>
          <h3>What does burn after reading do?</h3>
          <p>It's on by default. The first download deletes the drop, even if decryption fails. Opening the link only shows the "Open drop" page, so a link preview in Slack or iMessage doesn't burn it. It goes when someone clicks "Open encrypted drop".</p>
          <h3>How big can a drop be?</h3>
          <p>Up to 16 MiB, a secret message or a small file.</p>
          <h3>Is it open source? Can I self-host?</h3>
          <p>Yes. The source is at <a href="https://github.com/donkeyx/dead-drop">github.com/donkeyx/dead-drop</a>, and you can run your own with the Docker image or the Helm chart.</p>
          <h3>How is it different from Privnote, OneTimeSecret or Bitwarden Send?</h3>
          <p>Same basic idea as Privnote and OneTimeSecret: a self-destructing message behind a one-time link. Bitwarden Send does this too if you already use Bitwarden. dead-drop also takes small files, does an end-to-end encrypted file share in the browser, and you can check the code or host it yourself.</p>
        </section>
      </section>
      <section class="panel" id="reveal-panel" hidden hx-boost="false">
        <h2>Open drop</h2>
        <p class="warning">The first download consumes burn-after-read drops, even if decryption fails.</p>
        <label for="reveal-passphrase">Passphrase, if required</label>
        <div class="input-with-action">
          <input id="reveal-passphrase" type="password" autocomplete="off">
          <button class="visibility-toggle" type="button" data-toggle-visibility="reveal-passphrase" aria-label="Show passphrase" title="Show passphrase"></button>
        </div>
        <button id="open-drop" type="button">Open encrypted drop</button>
        <output id="reveal-result" aria-live="polite"></output>
      </section>
    </main>
    <p class="foot">A <b>donkeyx</b> drop. Encrypt first. Leave nothing the operator can read. <a href="/about">How it works</a></p>
    <p class="foot meta"><span id="drop-stats" hx-action="/api/v1/stats" hx-method="get" hx-trigger="load, refresh-stats from:body" hx-target="#drop-stats" hx-swap="innerHTML" hx-pending="#stats-pending" hx-config="timeout:10s" hx-status:4xx="swap:textContent target:#stats-error" hx-status:5xx="swap:textContent target:#stats-error"><span id="stat-created">0</span> created · <span id="stat-burned">0</span> burned · <span id="stat-expired">0</span> expired</span><span class="ver">v{{.Version}}</span><span id="stats-error" class="error"></span></p>
    <template id="stats-pending"><span class="muted">Counting drops…</span></template>
  </div>
  <script src="/static/wasm_exec.js"></script>
  <script src="/static/deaddrop.js"></script>
  <script src="/static/htmx.min.js?v=2"></script>
  <script src="/static/hx-pending.js?v=1"></script>
  <script src="/static/ui.js?v=10"></script>
</body>
</html>`

const aboutPage = `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>How dead-drop works</title>
  <meta name="description" content="How dead-drop works: the secret is encrypted in your browser or the CLI before upload, the server only stores ciphertext, and the key stays in the URL fragment.">
  <link rel="canonical" href="{{.SiteURL}}/about">
  <meta property="og:type" content="website">
  <meta property="og:site_name" content="dead-drop">
  <meta property="og:title" content="How dead-drop works">
  <meta property="og:description" content="How dead-drop works: the secret is encrypted before upload, the server only stores ciphertext, and the key stays in the URL fragment.">
  <meta property="og:url" content="{{.SiteURL}}/about">
  <meta property="og:image" content="{{.SiteURL}}/static/og.png">
  <meta name="twitter:card" content="summary_large_image">
  <meta name="twitter:title" content="How dead-drop works">
  <meta name="twitter:image" content="{{.SiteURL}}/static/og.png">
  <link rel="icon" href="/static/favicon.ico?v=1" sizes="any">
  <link rel="stylesheet" href="/static/skin.css?v=14">
  <meta name="htmx-config" content='{"transitions":true}'>
</head>
<body hx-boost="false">
  <div class="hold-lamp" aria-hidden="true"></div>
  <div class="hold-dust" aria-hidden="true"></div>
  <div class="wrap info-page">
    <header class="brand">
      <img src="/static/mark.jpg?v=1" width="88" height="88" alt="">
      <div>
        <h1>dead-drop</h1>
        <p class="tag">A transparent envelope for secrets.</p>
        <span class="org">donkeyx</span>
      </div>
    </header>
    <main class="panel">
      <h2>How it works</h2>
      <p>The secret is encrypted before it is uploaded. The server only ever stores ciphertext. The key lives in the URL fragment after <code>#</code> — browsers do not send that to the server.</p>
      <h2>Three ways</h2>
      <ul>
        <li><b>Browser</b> — this site. Fast. You trust the JavaScript we served you.</li>
        <li><b>CLI</b> — encrypt on your machine. Use it to <code>get</code> a drop, or <code>put</code> to a server you run if you do not trust this origin's JS. Hosted create is browser-only (human check).</li>
        <li><b>Your own instance</b> — same protocol, Docker or Helm. Then the CLI talks to you.</li>
      </ul>
      <pre><code>curl -fsSL https://raw.githubusercontent.com/donkeyx/dead-drop/master/install.sh | sh
dead-drop get -out secret.txt 'https://drop.donkeyx.dev/s/ID#KEY'</code></pre>
      <p>Pin a tag instead of <code>master</code> if you do not want to pipe latest. Checksums are verified. <code>go install github.com/donkeyx/dead-drop/cmd/dead-drop@latest</code> if you already have Go.</p>
      <h2>What to trust</h2>
      <ul>
        <li>The source is public at <a href="https://github.com/donkeyx/dead-drop">github.com/donkeyx/dead-drop</a>.</li>
        <li>Burn-after-read is atomic: one successful download consumes a drop.</li>
        <li>Client-side encryption is not a promise that this host is harmless. Verify the code or run your own.</li>
      </ul>
      <p class="warning">Do not use this for anything where you cannot accept a compromised browser, server, or deploy.</p>
      <p class="foot"><a href="/">Back to dead-drop</a></p>
      <p class="foot meta"><span id="drop-stats" hx-action="/api/v1/stats" hx-method="get" hx-trigger="load" hx-target="#drop-stats" hx-swap="innerHTML" hx-pending="#stats-pending" hx-config="timeout:10s" hx-status:4xx="swap:textContent target:#stats-error" hx-status:5xx="swap:textContent target:#stats-error"><span id="stat-created">0</span> created · <span id="stat-burned">0</span> burned · <span id="stat-expired">0</span> expired</span><span class="ver">v{{.Version}}</span><span id="stats-error" class="error"></span></p>
      <template id="stats-pending"><span class="muted">Counting drops…</span></template>
    </main>
  </div>
  <script src="/static/htmx.min.js?v=2"></script>
  <script src="/static/hx-pending.js?v=1"></script>
</body>
</html>`

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok\n"))
}

func (s *Server) handleStartupz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("started\n"))
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	// Postgres schema must be at least what this build needs. In prod the
	// migrate hook Job runs before the new pods, so this only fails if that
	// didn't happen.
	if sv, ok := s.st.(schemaVersioner); ok {
		required, err := store.RequiredSchemaVersion()
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, "storage_full", "storage not ready")
			return
		}
		current, err := sv.SchemaVersion(r.Context())
		if err != nil || current < required {
			if err == nil {
				s.log.Warn("schema behind", "current", current, "required", required)
			}
			writeErr(w, http.StatusServiceUnavailable, "storage_full", "schema not ready")
			return
		}
	}
	// Store is open if we have a process lock; Count is a cheap touch.
	if _, err := s.st.Count(r.Context()); err != nil {
		writeErr(w, http.StatusServiceUnavailable, "storage_full", "storage not ready")
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ready\n"))
}

type createJSON struct {
	Blob          string `json:"blob"`
	TTLSeconds    *int64 `json:"ttl_seconds"`
	BurnAfterRead *bool  `json:"burn_after_read"`
}

type createResp struct {
	ID            string    `json:"id"`
	ExpiresAt     time.Time `json:"expires_at"`
	BurnAfterRead bool      `json:"burn_after_read"`
	Size          int64     `json:"size"`
	Path          string    `json:"path"`
}

func (s *Server) handleCreate(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r, s.cfg)
	if err := s.checkCreateProof(r, ip); err != nil {
		s.log.Info("create blocked by turnstile", "err", err)
		writeErr(w, http.StatusForbidden, "human_check", "human check required")
		return
	}
	key := ratelimit.Key(ip)
	if ok, retry := s.create.Allow(key, time.Now()); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(retry.Seconds())+1))
		writeErr(w, http.StatusTooManyRequests, "rate_limit", "too many creates")
		return
	}

	if r.ContentLength > largeBlob || (r.ContentLength < 0 && s.cfg.MaxBytes > largeBlob) {
		release, ok := s.acquireLarge(r.Context())
		if !ok {
			writeBusy(w)
			return
		}
		defer release()
	}

	r.Body = http.MaxBytesReader(w, r.Body, s.cfg.MaxBytes+1024)

	var (
		blobBytes []byte
		ttl       = s.cfg.DefaultTTL
		burn      = true
	)

	ct := r.Header.Get("Content-Type")
	switch {
	case strings.HasPrefix(ct, "application/json"):
		var body createJSON
		dec := json.NewDecoder(io.LimitReader(r.Body, s.cfg.MaxBytes+2048))
		if err := dec.Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, "bad_request", "invalid json")
			return
		}
		b, err := base64.RawURLEncoding.DecodeString(body.Blob)
		if err != nil {
			b, err = base64.URLEncoding.DecodeString(body.Blob)
		}
		if err != nil {
			writeErr(w, http.StatusBadRequest, "bad_blob", "invalid blob encoding")
			return
		}
		blobBytes = b
		if body.TTLSeconds != nil {
			if *body.TTLSeconds < 0 {
				writeErr(w, http.StatusBadRequest, "bad_ttl", "ttl_seconds must be >= 0")
				return
			}
			ttl = time.Duration(*body.TTLSeconds) * time.Second
		}
		if body.BurnAfterRead != nil {
			burn = *body.BurnAfterRead
		}
	default:
		// application/octet-stream (preferred)
		b, err := io.ReadAll(r.Body)
		if err != nil {
			// MaxBytesReader returns error when too large
			if strings.Contains(err.Error(), "request body too large") {
				writeErr(w, http.StatusRequestEntityTooLarge, "too_large", "body exceeds max size")
				return
			}
			writeErr(w, http.StatusBadRequest, "bad_request", "read body failed")
			return
		}
		blobBytes = b
		if h := r.Header.Get("X-Seal-TTL"); h != "" {
			d, err := time.ParseDuration(h)
			if err != nil {
				writeErr(w, http.StatusBadRequest, "bad_ttl", "X-Seal-TTL must be a Go duration (e.g. 24h)")
				return
			}
			ttl = d
		}
		if h := r.Header.Get("X-Seal-Burn"); h != "" {
			switch h {
			case "1", "true", "TRUE", "yes":
				burn = true
			case "0", "false", "FALSE", "no":
				burn = false
			default:
				writeErr(w, http.StatusBadRequest, "bad_request", "X-Seal-Burn must be 0 or 1")
				return
			}
		}
	}

	if int64(len(blobBytes)) > s.cfg.MaxBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, "too_large", "body exceeds max size")
		return
	}
	if err := validateSEALFraming(blobBytes); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_blob", err.Error())
		return
	}
	if ttl < s.cfg.MinTTL || ttl > s.cfg.MaxTTL {
		writeErr(w, http.StatusBadRequest, "bad_ttl", "ttl out of allowed range")
		return
	}
	if s.createBytes != nil {
		if ok, retry := s.createBytes.AllowN(key, int64(len(blobBytes)), time.Now()); !ok {
			w.Header().Set("Retry-After", strconv.Itoa(int(retry.Seconds())+1))
			writeErr(w, http.StatusTooManyRequests, "rate_limit", "too many bytes created, wait and try again")
			return
		}
	}
	if s.cfg.MaxTotalBytes > 0 {
		used, err := s.st.Usage(r.Context())
		if err != nil {
			s.log.Error("usage failed", "err", err)
			writeErr(w, http.StatusServiceUnavailable, "storage_full", "storage error")
			return
		}
		if used+int64(len(blobBytes)) > s.cfg.MaxTotalBytes {
			s.log.Warn("create refused, storage cap reached", "used", used, "cap", s.cfg.MaxTotalBytes)
			writeErr(w, http.StatusInsufficientStorage, "capacity", "this server is full right now, try again later")
			return
		}
	}

	now := time.Now().UTC()
	meta := store.Meta{
		CreatedAt:     now,
		ExpiresAt:     now.Add(ttl),
		BurnAfterRead: burn,
		Size:          int64(len(blobBytes)),
		FormatVersion: blob.VersionV1,
	}

	var id string
	var err error
	for attempt := 0; attempt < 5; attempt++ {
		id, err = mintID()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "bad_request", "id generation failed")
			return
		}
		meta.ID = id
		meta.HasPassphrase = blob.HasPassphrase(blobBytes)
		err = s.st.Create(r.Context(), meta, blobBytes)
		if err == nil {
			break
		}
		if errors.Is(err, store.ErrExists) {
			continue
		}
		s.log.Error("create failed", "err", err)
		writeErr(w, http.StatusServiceUnavailable, "storage_full", "storage error")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "bad_request", "could not allocate id")
		return
	}

	s.log.Info("secret created", "id", truncateID(id, s.cfg.LogIDsFull), "size", len(blobBytes), "burn", burn)
	s.dropStatsCache()
	observe.Created(r.Context())
	if meta.HasPassphrase {
		observe.Passphrase(r.Context())
	}
	writeJSON(w, http.StatusCreated, createResp{
		ID:            id,
		ExpiresAt:     meta.ExpiresAt,
		BurnAfterRead: burn,
		Size:          meta.Size,
		Path:          "/s/" + id,
	})
}

func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	c, err := s.stats(r.Context())
	if err != nil {
		s.log.Error("stats failed", "err", err)
		if r.Header.Get("HX-Request") == "true" {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("stats unavailable"))
			return
		}
		writeErr(w, http.StatusServiceUnavailable, "storage_full", "storage error")
		return
	}
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(statsPartials(c)))
		return
	}
	writeJSON(w, http.StatusOK, c)
}

// statsTTL is how long /api/v1/stats serves a cached copy, so the public
// counters cannot be used to hammer the database.
const statsTTL = 10 * time.Second

func (s *Server) stats(ctx context.Context) (store.Counters, error) {
	s.statsMu.Lock()
	defer s.statsMu.Unlock()
	if !s.statsAt.IsZero() && time.Since(s.statsAt) < statsTTL {
		return s.statsVal, nil
	}
	c, err := s.st.Stats(ctx)
	if err != nil {
		return c, err
	}
	s.statsVal, s.statsAt = c, time.Now()
	return c, nil
}

// dropStatsCache makes the next /api/v1/stats read the store, so this pod's
// own creates and burns show up straight away. Floods of stats requests with
// nothing happening still hit the cache.
func (s *Server) dropStatsCache() {
	s.statsMu.Lock()
	s.statsAt = time.Time{}
	s.statsMu.Unlock()
}

func statsPartials(c store.Counters) string {
	return `<hx-partial hx-target="#stat-created" hx-swap="textContent">` + formatCount(c.Created) + `</hx-partial>` +
		`<hx-partial hx-target="#stat-burned" hx-swap="textContent">` + formatCount(c.Burned) + `</hx-partial>` +
		`<hx-partial hx-target="#stat-expired" hx-swap="textContent">` + formatCount(c.Expired) + `</hx-partial>`
}

func formatCount(n int64) string {
	neg := n < 0
	if neg {
		n = -n
	}
	s := strconv.FormatInt(n, 10)
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	lead := len(s) % 3
	if lead == 0 {
		lead = 3
	}
	b.WriteString(s[:lead])
	for i := lead; i < len(s); i += 3 {
		b.WriteByte(',')
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

func (s *Server) handleGet(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	ip := clientIP(r, s.cfg)
	if ok, retry := s.get.Allow(ratelimit.Key(ip), time.Now()); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(retry.Seconds())+1))
		writeErr(w, http.StatusTooManyRequests, "rate_limit", "too many fetches")
		return
	}

	id := r.PathValue("id")
	if !store.ValidID(id) {
		writeErr(w, http.StatusNotFound, "not_found", "not found")
		return
	}

	// Big drops are held in memory while they are read and written out, so
	// only a few run at once. Size is a cheap lookup; Take stays the one
	// atomic read-and-burn.
	size, err := s.st.Size(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		observe.Fetched(r.Context(), "not_found")
		writeErr(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	if err != nil {
		s.log.Error("size failed", "id", truncateID(id, s.cfg.LogIDsFull), "err", err)
		writeErr(w, http.StatusServiceUnavailable, "storage_full", "storage error")
		return
	}
	if size > largeBlob {
		release, ok := s.acquireLarge(r.Context())
		if !ok {
			writeBusy(w)
			return
		}
		defer release()
	}

	// Normative: Take only — never Get-then-Delete.
	rec, err := s.st.Take(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			observe.Fetched(r.Context(), "not_found")
			writeErr(w, http.StatusNotFound, "not_found", "not found")
			return
		}
		s.log.Error("take failed", "id", truncateID(id, s.cfg.LogIDsFull), "err", err)
		writeErr(w, http.StatusServiceUnavailable, "storage_full", "storage error")
		return
	}

	s.dropStatsCache()
	observe.Fetched(r.Context(), "ok")
	if rec.Meta.BurnAfterRead {
		observe.Burned(r.Context())
	}
	w.Header().Set("X-Seal-Burn-After-Read", strconv.FormatBool(rec.Meta.BurnAfterRead))
	w.Header().Set("X-Seal-Expires-At", rec.Meta.ExpiresAt.UTC().Format(time.RFC3339))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")

	if r.URL.Query().Get("alt") == "json" {
		writeBlobJSON(w, rec)
		return
	}

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.Itoa(len(rec.Blob)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(rec.Blob)
}

type errBody struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

func writeErr(w http.ResponseWriter, code int, errCode, msg string) {
	writeJSON(w, code, errBody{Error: errCode, Message: msg})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// largeBlob is the size above which a read or create takes a slot of
// Server.large. largeWait is how long a request waits for one.
const largeBlob = 1 << 20

var largeWait = 10 * time.Second

func (s *Server) acquireLarge(ctx context.Context) (release func(), ok bool) {
	if s.large == nil {
		return func() {}, true
	}
	t := time.NewTimer(largeWait)
	defer t.Stop()
	select {
	case s.large <- struct{}{}:
		return func() { <-s.large }, true
	case <-t.C:
		return nil, false
	case <-ctx.Done():
		return nil, false
	}
}

func writeBusy(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "5")
	writeErr(w, http.StatusServiceUnavailable, "busy", "busy with large drops, try again shortly")
}

// writeBlobJSON streams the alt=json body, so the base64 form of a big blob
// is never held in memory as one string. Same fields and order as before.
func writeBlobJSON(w http.ResponseWriter, rec store.Record) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, `{"blob":"`)
	enc := base64.NewEncoder(base64.RawURLEncoding, w)
	_, _ = enc.Write(rec.Blob)
	_ = enc.Close()
	_, _ = fmt.Fprintf(w, `","burn_after_read":%t,"expires_at":%q,"size":%d}`+"\n",
		rec.Meta.BurnAfterRead, rec.Meta.ExpiresAt.UTC().Format(time.RFC3339), len(rec.Blob))
}

func mintID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func truncateID(id string, full bool) string {
	if full || len(id) < 6 {
		return id
	}
	return id[:2] + "…" + id[len(id)-2:]
}

func validateSEALFraming(b []byte) error {
	// Minimum package size from design (no passphrase): 48 + empty envelope still > 8
	if len(b) < 8+24+16 {
		return errors.New("package too small")
	}
	if string(b[0:4]) != blob.Magic {
		return errors.New("bad magic")
	}
	if b[4] != blob.VersionV1 {
		return errors.New("unsupported version")
	}
	return nil
}

func clientIP(r *http.Request, cfg config.Config) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if !cfg.TrustProxy {
		return host
	}
	// Trusted proxy: only if peer in allowlist (simplified: check first CIDR match on peer)
	peer := net.ParseIP(host)
	if peer == nil || !ipInAnyCIDR(peer, cfg.TrustedProxies) {
		return host
	}
	// Walk X-Forwarded-For from the right: each trusted proxy appends the
	// address it saw, so the first entry that is not a trusted proxy is the
	// client. Entries to the left of it are whatever the client sent.
	if xff := r.Header.Values("X-Forwarded-For"); len(xff) > 0 {
		parts := strings.Split(strings.Join(xff, ","), ",")
		for i := len(parts) - 1; i >= 0; i-- {
			p := strings.TrimSpace(parts[i])
			ip := net.ParseIP(p)
			if ip == nil {
				// junk in the chain: stop at the last address we could trust
				return host
			}
			if !ipInAnyCIDR(ip, cfg.TrustedProxies) {
				return ip.String()
			}
			host = ip.String()
		}
		return host
	}
	if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
		if ip := net.ParseIP(xri); ip != nil {
			return ip.String()
		}
	}
	return host
}

func ipInAnyCIDR(ip net.IP, cidrs []string) bool {
	for _, c := range cidrs {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			if c == ip.String() {
				return true
			}
			continue
		}
		if n.Contains(ip) {
			return true
		}
	}
	return false
}
