// Package ratelimit is a small in-memory fixed-window limiter keyed by client.
//
// It is per process: with replicas each pod keeps its own buckets.
package ratelimit

import (
	"net"
	"sync"
	"time"
)

// DefaultMaxKeys caps how many clients one limiter tracks. A bucket is about
// 100-150 bytes, so the cap keeps the table to a few MiB even under a flood of
// new addresses. When the table is full, unseen clients are refused until old
// buckets expire.
const DefaultMaxKeys = 50_000

// Limiter allows up to limit units per key in each window. Allow counts one
// unit (a request); AllowN counts n (for example bytes).
type Limiter struct {
	mu      sync.Mutex
	limit   int64
	window  time.Duration
	maxKeys int
	lastGC  time.Time
	buckets map[string]*bucket
}

type bucket struct {
	used  int64
	start time.Time
}

// New returns a limiter of limit requests per window.
func New(limit int, window time.Duration) *Limiter {
	return NewBudget(int64(limit), window)
}

// NewBudget returns a limiter of limit units (for example bytes) per window.
func NewBudget(limit int64, window time.Duration) *Limiter {
	if limit <= 0 {
		limit = 1
	}
	if window <= 0 {
		window = time.Minute
	}
	return &Limiter{
		limit:   limit,
		window:  window,
		maxKeys: DefaultMaxKeys,
		buckets: make(map[string]*bucket),
	}
}

// WithMaxKeys sets the cap on tracked clients (n <= 0 keeps the default).
func (l *Limiter) WithMaxKeys(n int) *Limiter {
	l.mu.Lock()
	defer l.mu.Unlock()
	if n > 0 {
		l.maxKeys = n
	}
	return l
}

// Allow records one request for key and reports whether it is within the limit.
func (l *Limiter) Allow(key string, now time.Time) (ok bool, retryAfter time.Duration) {
	return l.AllowN(key, 1, now)
}

// AllowN records n units for key and reports whether they fit in the window.
// Expired buckets are swept at most once per window, inside the call, so the
// table never holds more than one window of clients.
func (l *Limiter) AllowN(key string, n int64, now time.Time) (ok bool, retryAfter time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if now.Sub(l.lastGC) >= l.window {
		l.gcLocked(now)
		l.lastGC = now
	}

	b, found := l.buckets[key]
	if !found || now.Sub(b.start) >= l.window {
		if !found && len(l.buckets) >= l.maxKeys {
			return false, l.window
		}
		if n > l.limit {
			return false, l.window
		}
		l.buckets[key] = &bucket{used: n, start: now}
		return true, 0
	}
	if b.used+n > l.limit {
		left := l.window - now.Sub(b.start)
		if left < time.Second {
			left = time.Second
		}
		return false, left
	}
	b.used += n
	return true, 0
}

// GC drops buckets whose window has ended.
func (l *Limiter) GC(now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.gcLocked(now)
}

func (l *Limiter) gcLocked(now time.Time) {
	for k, b := range l.buckets {
		if now.Sub(b.start) >= l.window {
			delete(l.buckets, k)
		}
	}
}

// Len is the number of tracked clients.
func (l *Limiter) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.buckets)
}

// Key turns a client IP into a limiter key. IPv6 clients are keyed by their
// /64, since one host usually gets a whole /64 and can rotate through it.
// Anything that is not an IP is used as is.
func Key(ip string) string {
	p := net.ParseIP(ip)
	if p == nil {
		return ip
	}
	if v4 := p.To4(); v4 != nil {
		return v4.String()
	}
	return p.Mask(net.CIDRMask(64, 128)).String() + "/64"
}
