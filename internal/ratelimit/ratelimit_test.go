package ratelimit

import (
	"fmt"
	"testing"
	"time"
)

func TestAllowWindow(t *testing.T) {
	l := New(2, time.Minute)
	now := time.Unix(1000, 0)
	for i := 0; i < 2; i++ {
		if ok, _ := l.Allow("a", now); !ok {
			t.Fatalf("request %d refused", i)
		}
	}
	if ok, retry := l.Allow("a", now); ok || retry <= 0 {
		t.Fatalf("third request ok=%v retry=%v", ok, retry)
	}
	if ok, _ := l.Allow("b", now); !ok {
		t.Fatal("other key refused")
	}
	if ok, _ := l.Allow("a", now.Add(time.Minute)); !ok {
		t.Fatal("new window refused")
	}
}

func TestAllowNBudget(t *testing.T) {
	l := NewBudget(100, time.Minute)
	now := time.Unix(1000, 0)
	if ok, _ := l.AllowN("a", 60, now); !ok {
		t.Fatal("60 refused")
	}
	if ok, _ := l.AllowN("a", 50, now); ok {
		t.Fatal("110 of 100 allowed")
	}
	if ok, _ := l.AllowN("a", 40, now); !ok {
		t.Fatal("100 of 100 refused")
	}
	if ok, _ := l.AllowN("b", 101, now); ok {
		t.Fatal("single request over the budget allowed")
	}
}

func TestSweepsExpiredBuckets(t *testing.T) {
	l := New(5, time.Minute)
	now := time.Unix(1000, 0)
	for i := 0; i < 100; i++ {
		l.Allow(fmt.Sprintf("10.0.0.%d", i), now)
	}
	if l.Len() != 100 {
		t.Fatalf("len=%d", l.Len())
	}
	// the next call after a full window sweeps the old buckets without any GC call
	l.Allow("fresh", now.Add(time.Minute+time.Second))
	if l.Len() != 1 {
		t.Fatalf("len after sweep=%d, want 1", l.Len())
	}
}

func TestMaxKeys(t *testing.T) {
	l := New(5, time.Minute).WithMaxKeys(3)
	now := time.Unix(1000, 0)
	for _, k := range []string{"a", "b", "c"} {
		if ok, _ := l.Allow(k, now); !ok {
			t.Fatalf("%s refused", k)
		}
	}
	if ok, _ := l.Allow("d", now); ok {
		t.Fatal("key over the cap allowed")
	}
	if ok, _ := l.Allow("a", now); !ok {
		t.Fatal("known key refused while full")
	}
	if ok, _ := l.Allow("d", now.Add(time.Minute)); !ok {
		t.Fatal("new key refused after the window freed the table")
	}
}

func TestKey(t *testing.T) {
	cases := map[string]string{
		"203.0.113.7":             "203.0.113.7",
		"::ffff:203.0.113.7":      "203.0.113.7",
		"2001:db8:1:2:aaaa::1":    "2001:db8:1:2::/64",
		"2001:db8:1:2:ffff:1:2:3": "2001:db8:1:2::/64",
		"not-an-ip":               "not-an-ip",
	}
	for in, want := range cases {
		if got := Key(in); got != want {
			t.Errorf("Key(%q)=%q want %q", in, got, want)
		}
	}
}
