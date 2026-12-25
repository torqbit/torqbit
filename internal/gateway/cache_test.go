package gateway

import (
	"encoding/json"
	"testing"
	"time"
)

func body(t *testing.T, s string) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestCacheKeyCanonicalization(t *testing.T) {
	a := CacheKey("team", endpointChat, "gpt-4o", body(t, `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"temperature":0}`))
	b := CacheKey("team", endpointChat, "gpt-4o", body(t, `{ "temperature": 0, "messages": [ {"content":"hi", "role":"user"} ], "model":"x", "user":"u1", "stream":false }`))
	if a != b {
		t.Fatal("equivalent requests must share a key (field order, whitespace, ignored fields)")
	}
	if a == CacheKey("other-team", endpointChat, "gpt-4o", body(t, `{"messages":[{"role":"user","content":"hi"}],"temperature":0}`)) {
		t.Fatal("team scope must change the key")
	}
	if a == CacheKey("team", endpointChat, "gpt-4o-mini", body(t, `{"messages":[{"role":"user","content":"hi"}],"temperature":0}`)) {
		t.Fatal("effective model must change the key")
	}
	if a == CacheKey("team", endpointChat, "gpt-4o", body(t, `{"messages":[{"role":"user","content":"hi!"}],"temperature":0}`)) {
		t.Fatal("prompt must change the key")
	}
}

func TestCacheHitMissAndTTL(t *testing.T) {
	now := t0
	c := NewCache(time.Minute, 10, 0)
	c.SetClock(func() time.Time { return now })
	if _, ok := c.Get("k"); ok {
		t.Fatal("unexpected hit")
	}
	c.Set("k", &CachedResponse{Status: 200, Body: []byte("x")})
	if r, ok := c.Get("k"); !ok || string(r.Body) != "x" {
		t.Fatal("expected hit")
	}
	now = now.Add(61 * time.Second)
	if _, ok := c.Get("k"); ok {
		t.Fatal("entry should have expired")
	}
	if h, m := c.Stats(); h != 1 || m != 2 {
		t.Fatalf("stats = %d hits / %d misses", h, m)
	}
	if c.Len() != 0 {
		t.Fatal("expired entry should be removed on access")
	}
}

func TestCacheLRUEviction(t *testing.T) {
	c := NewCache(0, 2, 0)
	c.Set("a", &CachedResponse{})
	c.Set("b", &CachedResponse{})
	c.Get("a") // a is now most recent
	c.Set("c", &CachedResponse{})
	if _, ok := c.Get("b"); ok {
		t.Fatal("b should have been evicted")
	}
	if _, ok := c.Get("a"); !ok {
		t.Fatal("a should survive")
	}
}

func TestCacheRejectsOversized(t *testing.T) {
	c := NewCache(0, 10, 4)
	if c.Set("k", &CachedResponse{Body: []byte("12345")}) {
		t.Fatal("oversized body should not be cached")
	}
}
