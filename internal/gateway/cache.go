package gateway

import (
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// CachedResponse is a stored upstream response.
type CachedResponse struct {
	Status           int
	Header           http.Header
	Body             []byte
	PromptTokens     int64
	CompletionTokens int64
	storedAt         time.Time
}

type cacheEntry struct {
	key  string
	resp *CachedResponse
}

// Cache is a TTL + LRU exact-match response cache keyed by SHA-256 of the
// canonicalized request. Only hashes are kept as keys; prompts are not
// stored apart from inside the cached response body itself, in memory.
type Cache struct {
	mu         sync.Mutex
	ttl        time.Duration
	maxEntries int
	maxBytes   int
	ll         *list.List
	items      map[string]*list.Element
	now        func() time.Time

	hits, misses atomic.Int64
}

// NewCache builds a cache. maxEntries <= 0 means 10,000; maxEntryBytes <= 0
// means 1 MiB.
func NewCache(ttl time.Duration, maxEntries, maxEntryBytes int) *Cache {
	if maxEntries <= 0 {
		maxEntries = 10000
	}
	if maxEntryBytes <= 0 {
		maxEntryBytes = 1 << 20
	}
	return &Cache{ttl: ttl, maxEntries: maxEntries, maxBytes: maxEntryBytes, ll: list.New(), items: map[string]*list.Element{}, now: time.Now}
}

// SetClock replaces the time source (tests).
func (c *Cache) SetClock(now func() time.Time) { c.now = now }

// fields that do not change the completion and are excluded from the key.
var cacheIgnoredFields = []string{"stream", "stream_options", "user"}

// CacheKey hashes scope (team or ""), endpoint, model and the request body
// with ignored fields removed. JSON is canonicalized (sorted keys, no
// whitespace) so equivalent requests share a key.
func CacheKey(scope, endpoint, model string, body map[string]json.RawMessage) string {
	m := make(map[string]any, len(body))
	for k, v := range body {
		skip := k == "model"
		for _, ig := range cacheIgnoredFields {
			skip = skip || k == ig
		}
		if skip {
			continue
		}
		var x any
		if err := json.Unmarshal(v, &x); err != nil {
			x = string(v)
		}
		m[k] = x
	}
	canon, _ := json.Marshal(m) // encoding/json sorts map keys
	h := sha256.New()
	for _, part := range []string{scope, endpoint, model} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	h.Write(canon)
	return hex.EncodeToString(h.Sum(nil))
}

// Get returns a fresh entry and records a hit or miss.
func (c *Cache) Get(key string) (*CachedResponse, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		c.misses.Add(1)
		return nil, false
	}
	e := el.Value.(*cacheEntry)
	if c.ttl > 0 && c.now().Sub(e.resp.storedAt) > c.ttl {
		c.ll.Remove(el)
		delete(c.items, key)
		c.misses.Add(1)
		return nil, false
	}
	c.ll.MoveToFront(el)
	c.hits.Add(1)
	return e.resp, true
}

// Set stores a response, evicting the least recently used entries.
// Oversized bodies are ignored.
func (c *Cache) Set(key string, r *CachedResponse) bool {
	if len(r.Body) > c.maxBytes {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	r.storedAt = c.now()
	if el, ok := c.items[key]; ok {
		el.Value.(*cacheEntry).resp = r
		c.ll.MoveToFront(el)
		return true
	}
	c.items[key] = c.ll.PushFront(&cacheEntry{key: key, resp: r})
	for c.ll.Len() > c.maxEntries {
		old := c.ll.Back()
		c.ll.Remove(old)
		delete(c.items, old.Value.(*cacheEntry).key)
	}
	return true
}

// Len returns the number of entries (including expired, not yet evicted).
func (c *Cache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ll.Len()
}

// Stats returns hit and miss counts.
func (c *Cache) Stats() (hits, misses int64) { return c.hits.Load(), c.misses.Load() }
