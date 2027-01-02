// Package config holds server defaults (env DEADDROP_*).
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config is process configuration for dead-drop serve.
type Config struct {
	Addr        string
	MetricsAddr string // empty = do not serve /metrics
	DataDir     string
	StaticDir   string
	Store       string // sqlite | fs
	DatabaseURL string
	// AutoMigrate runs Postgres migrations when serve/expire open the store.
	// Default true for local dev. The Helm chart sets it false in prod, where
	// the migrate hook Job runs them instead.
	AutoMigrate    bool
	MaxBytes       int64
	DefaultTTL     time.Duration
	MaxTTL         time.Duration
	MinTTL         time.Duration
	TrustProxy     bool
	TrustedProxies []string // CIDRs
	LogIDsFull     bool

	// MaxTotalBytes caps the bytes of all live drops (0 = no cap).
	MaxTotalBytes int64
	// CreateBytesPerIP is the byte budget of one client per CreateWindow.
	CreateBytesPerIP int64
	// LargeTransfers is how many reads/creates of big blobs run at once.
	LargeTransfers int
	// DBMaxConns caps open Postgres connections per process.
	DBMaxConns int

	// Rate limits (lenient v1 defaults; PR8 may tune).
	CreatePerIP  int
	CreateWindow time.Duration
	GetPerIP     int
	GetWindow    time.Duration

	// Turnstile is optional. Empty secret keeps current behaviour (self-host / CI).
	TurnstileSiteKey   string
	TurnstileSecret    string
	TurnstileVerifyURL string
	SmokeBypass        string
}

// LoadFromEnv reads DEADDROP_* with sensible defaults from DESIGN.md.
func LoadFromEnv() (Config, error) {
	c := Config{
		Addr:               env("DEADDROP_ADDR", ":8080"),
		MetricsAddr:        env("DEADDROP_METRICS_ADDR", ""),
		DataDir:            env("DEADDROP_DATA", "./data"),
		StaticDir:          env("DEADDROP_STATIC", "./web/static"),
		Store:              strings.ToLower(env("DEADDROP_STORE", "sqlite")),
		DatabaseURL:        env("DEADDROP_DATABASE_URL", ""),
		AutoMigrate:        envBool("DEADDROP_AUTO_MIGRATE", true),
		MaxBytes:           envInt64("DEADDROP_MAX_BYTES", 16<<20),
		DefaultTTL:         envDuration("DEADDROP_DEFAULT_TTL", 24*time.Hour),
		MaxTTL:             envDuration("DEADDROP_MAX_TTL", 7*24*time.Hour),
		MinTTL:             envDuration("DEADDROP_MIN_TTL", 5*time.Minute),
		TrustProxy:         envBool("DEADDROP_TRUST_PROXY", false),
		LogIDsFull:         env("DEADDROP_LOG_IDS", "truncate") == "full",
		MaxTotalBytes:      envInt64("DEADDROP_MAX_TOTAL_BYTES", 2<<30),
		CreateBytesPerIP:   envInt64("DEADDROP_CREATE_BYTES_PER_IP", 128<<20),
		LargeTransfers:     envInt("DEADDROP_LARGE_TRANSFERS", 2),
		DBMaxConns:         envInt("DEADDROP_DB_MAX_CONNS", 10),
		CreatePerIP:        20,
		CreateWindow:       15 * time.Minute,
		GetPerIP:           60,
		GetWindow:          15 * time.Minute,
		TurnstileSiteKey:   env("DEADDROP_TURNSTILE_SITE_KEY", ""),
		TurnstileSecret:    env("DEADDROP_TURNSTILE_SECRET", ""),
		TurnstileVerifyURL: env("DEADDROP_TURNSTILE_VERIFY_URL", ""),
		SmokeBypass:        env("DEADDROP_SMOKE_BYPASS", ""),
	}
	if raw := env("DEADDROP_TRUSTED_PROXIES", ""); raw != "" {
		for _, p := range strings.Split(raw, ",") {
			p = strings.TrimSpace(p)
			if p != "" {
				c.TrustedProxies = append(c.TrustedProxies, p)
			}
		}
	}
	if c.TrustProxy && len(c.TrustedProxies) == 0 {
		return c, fmt.Errorf("DEADDROP_TRUST_PROXY=true requires DEADDROP_TRUSTED_PROXIES")
	}
	if c.Store != "sqlite" && c.Store != "fs" && c.Store != "postgres" {
		return c, fmt.Errorf("DEADDROP_STORE must be sqlite, fs, or postgres")
	}
	if c.Store == "postgres" && c.DatabaseURL == "" {
		return c, fmt.Errorf("DEADDROP_STORE=postgres requires DEADDROP_DATABASE_URL")
	}
	if c.MaxTotalBytes < 0 || c.CreateBytesPerIP < 0 || c.LargeTransfers < 0 || c.DBMaxConns < 0 {
		return c, fmt.Errorf("DEADDROP_MAX_TOTAL_BYTES, DEADDROP_CREATE_BYTES_PER_IP, DEADDROP_LARGE_TRANSFERS and DEADDROP_DB_MAX_CONNS must be >= 0")
	}
	if c.DefaultTTL > c.MaxTTL || c.DefaultTTL < c.MinTTL {
		return c, fmt.Errorf("invalid TTL defaults")
	}
	return c, nil
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envBool(k string, def bool) bool {
	v := os.Getenv(k)
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return def
	}
	return b
}

func envInt(k string, def int) int {
	v := os.Getenv(k)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}

func envInt64(k string, def int64) int64 {
	v := os.Getenv(k)
	if v == "" {
		return def
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return def
	}
	return n
}

func envDuration(k string, def time.Duration) time.Duration {
	v := os.Getenv(k)
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return def
	}
	return d
}
