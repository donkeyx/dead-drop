package observe

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestRouteNeverIncludesID(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/secrets/abc123secretid", nil)
	if got := Route(req); got != "/api/v1/secrets/{id}" {
		t.Fatalf("got %q", got)
	}
	req = httptest.NewRequest(http.MethodGet, "/s/abc123secretid", nil)
	if got := Route(req); got != "/s/{id}" {
		t.Fatalf("got %q", got)
	}
}

func TestMetricsHandlerAfterStart(t *testing.T) {
	if err := Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	Created(context.Background())
	Fetched(context.Background(), "ok")
	Fetched(context.Background(), "not_found")
	Burned(context.Background())
	Expired(context.Background(), 2)
	Passphrase(context.Background())

	rr := httptest.NewRecorder()
	MetricsHandler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d", rr.Code)
	}
	body, _ := io.ReadAll(rr.Body)
	got := string(body)
	for _, want := range []string{
		"deaddrop_secrets_created_total",
		"deaddrop_secrets_fetched_total",
		"deaddrop_secrets_burned_total",
		"deaddrop_secrets_expired_total",
		"deaddrop_secrets_passphrase_total",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %s in\n%s", want, got)
		}
	}
	if strings.Contains(got, "abc123") {
		t.Fatal("metrics leaked an id-like value")
	}
}

func TestSpansCarryNoIDOrClient(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(RedactSpans()),
		sdktrace.WithSpanProcessor(rec),
	)
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	h := otelhttp.NewHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), "dead-drop",
		otelhttp.WithTracerProvider(tp),
		otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string {
			return r.Method + " " + Route(r)
		}),
	)
	for _, path := range []string{"/api/v1/secrets/SeCrEtIdAbCdEf0123456?alt=json", "/s/SeCrEtIdAbCdEf0123456"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = "203.0.113.5:4321"
		req.Header.Set("X-Forwarded-For", "198.51.100.9")
		req.Header.Set("User-Agent", "agent-xyz/1.0")
		h.ServeHTTP(httptest.NewRecorder(), req)
	}
	spans := rec.Ended()
	if len(spans) != 2 {
		t.Fatalf("spans=%d", len(spans))
	}
	sawPath := false
	for _, s := range spans {
		for _, kv := range s.Attributes() {
			v := kv.Value.String()
			for _, bad := range []string{"SeCrEtId", "203.0.113.5", "198.51.100.9", "agent-xyz", "4321", "alt=json"} {
				if strings.Contains(v, bad) {
					t.Errorf("span %q attribute %s=%q leaks %q", s.Name(), kv.Key, v, bad)
				}
			}
			if kv.Key == "url.path" {
				sawPath = true
				if v != "/api/v1/secrets/{id}" && v != "/s/{id}" {
					t.Errorf("url.path=%q, want a route template", v)
				}
			}
		}
	}
	if !sawPath {
		t.Fatal("no url.path attribute: otelhttp changed what it records, recheck the redaction")
	}
}
