package gateway

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"sync"
	"time"
)

// LimitKind names the limit that rejected a request.
type LimitKind string

// Limit kinds.
const (
	LimitNone   LimitKind = ""
	LimitTPM    LimitKind = "tpm"
	LimitTPH    LimitKind = "tph"
	LimitBudget LimitKind = "monthly_budget_usd"
)

// Limits for one (team, model). Zero means unlimited.
type Limits struct {
	TPM              int64
	TPH              int64
	MonthlyBudgetUSD float64
}

// Decision is the outcome of a reservation attempt.
type Decision struct {
	Allowed    bool
	Limit      LimitKind
	Used       float64 // tokens or USD already consumed in the window
	Max        float64
	Requested  float64
	RetryAfter time.Duration
}

// Usage is a point-in-time view of one (team, model).
type Usage struct {
	Team             string    `json:"team"`
	Model            string    `json:"model"`
	TokensLastMinute int64     `json:"tokens_last_minute"`
	TokensLastHour   int64     `json:"tokens_last_hour"`
	Month            string    `json:"month"`
	MonthSpendUSD    float64   `json:"month_spend_usd"`
	Requests         int64     `json:"month_requests"`
	PromptTokens     int64     `json:"month_prompt_tokens"`
	CompletionTokens int64     `json:"month_completion_tokens"`
	Since            time.Time `json:"since"`
}

// Limiter enforces sliding-window token limits and monthly budgets.
type Limiter interface {
	// Reserve atomically checks limits and, if allowed, debits the estimate.
	Reserve(team, model string, l Limits, tokens int64, costUSD float64) (*Reservation, Decision)
	Usage(team, model string) Usage
	Snapshot() []Usage
}

// window is a sliding window made of fixed-size slots. Each slot remembers
// the epoch it belongs to, so stale slots are ignored without a sweeper.
type window struct {
	gran   int64 // slot width in nanoseconds
	counts []int64
	epochs []int64
}

func newWindow(span, gran time.Duration) *window {
	n := int(span / gran)
	return &window{gran: int64(gran), counts: make([]int64, n), epochs: make([]int64, n)}
}

func (w *window) n() int64 { return int64(len(w.counts)) }

func (w *window) add(now time.Time, at time.Time, v int64) {
	cur := now.UnixNano() / w.gran
	e := at.UnixNano() / w.gran
	if e <= cur-w.n() || e > cur { // slot already left the window (or clock skew)
		if v < 0 {
			return
		}
		e = cur
	}
	i := e % w.n()
	if w.epochs[i] != e {
		w.epochs[i], w.counts[i] = e, 0
	}
	w.counts[i] += v
	if w.counts[i] < 0 {
		w.counts[i] = 0
	}
}

func (w *window) sum(now time.Time) int64 {
	cur := now.UnixNano() / w.gran
	var s int64
	for i, e := range w.epochs {
		if e > cur-w.n() && e <= cur {
			s += w.counts[i]
		}
	}
	return s
}

// retryAfter returns how long until `need` more tokens fit under limit.
func (w *window) retryAfter(now time.Time, limit, need int64) time.Duration {
	span := time.Duration(w.gran * w.n())
	if need > limit {
		return span
	}
	cur := now.UnixNano() / w.gran
	target := w.sum(now) + need - limit
	var freed int64
	for e := cur - w.n() + 1; e <= cur; e++ {
		i := e % w.n()
		if w.epochs[i] == e {
			freed += w.counts[i]
		}
		if freed >= target {
			d := time.Duration((e+w.n())*w.gran - now.UnixNano())
			return max(d, time.Second)
		}
	}
	return span
}

type bucket struct {
	minute *window
	hour   *window

	month            string
	spendUSD         float64
	requests         int64
	promptTokens     int64
	completionTokens int64
	since            time.Time
}

type bucketKey struct{ team, model string }

// SlidingWindowLimiter is an in-memory, thread-safe Limiter. TPM uses 60
// one-second slots and TPH 60 one-minute slots, so the window slides with
// at most one slot of granularity error.
type SlidingWindowLimiter struct {
	mu      sync.Mutex
	buckets map[bucketKey]*bucket
	now     func() time.Time
}

// NewSlidingWindowLimiter returns an empty limiter.
func NewSlidingWindowLimiter() *SlidingWindowLimiter {
	return &SlidingWindowLimiter{buckets: map[bucketKey]*bucket{}, now: time.Now}
}

// SetClock replaces the time source (tests).
func (l *SlidingWindowLimiter) SetClock(now func() time.Time) { l.now = now }

func monthKey(t time.Time) string { return t.UTC().Format("2006-01") }

func (l *SlidingWindowLimiter) bucket(team, model string, now time.Time) *bucket {
	k := bucketKey{team, model}
	b, ok := l.buckets[k]
	if !ok {
		b = &bucket{minute: newWindow(time.Minute, time.Second), hour: newWindow(time.Hour, time.Minute), month: monthKey(now), since: now}
		l.buckets[k] = b
	}
	if m := monthKey(now); m != b.month {
		b.month, b.spendUSD, b.requests, b.promptTokens, b.completionTokens, b.since = m, 0, 0, 0, 0, now
	}
	return b
}

// Reserve implements Limiter.
func (l *SlidingWindowLimiter) Reserve(team, model string, lim Limits, tokens int64, costUSD float64) (*Reservation, Decision) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	b := l.bucket(team, model, now)

	if lim.MonthlyBudgetUSD > 0 && b.spendUSD+costUSD > lim.MonthlyBudgetUSD {
		next := time.Date(now.UTC().Year(), now.UTC().Month()+1, 1, 0, 0, 0, 0, time.UTC)
		return nil, Decision{Limit: LimitBudget, Used: b.spendUSD, Max: lim.MonthlyBudgetUSD, Requested: costUSD, RetryAfter: next.Sub(now)}
	}
	if lim.TPH > 0 {
		if used := b.hour.sum(now); used+tokens > lim.TPH {
			return nil, Decision{Limit: LimitTPH, Used: float64(used), Max: float64(lim.TPH), Requested: float64(tokens), RetryAfter: b.hour.retryAfter(now, lim.TPH, tokens)}
		}
	}
	if lim.TPM > 0 {
		if used := b.minute.sum(now); used+tokens > lim.TPM {
			return nil, Decision{Limit: LimitTPM, Used: float64(used), Max: float64(lim.TPM), Requested: float64(tokens), RetryAfter: b.minute.retryAfter(now, lim.TPM, tokens)}
		}
	}
	b.minute.add(now, now, tokens)
	b.hour.add(now, now, tokens)
	b.spendUSD += costUSD
	return &Reservation{l: l, key: bucketKey{team, model}, tokens: tokens, cost: costUSD, at: now, month: b.month}, Decision{Allowed: true}
}

// Usage implements Limiter.
func (l *SlidingWindowLimiter) Usage(team, model string) Usage {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	return l.usageLocked(bucketKey{team, model}, l.bucket(team, model, now), now)
}

func (l *SlidingWindowLimiter) usageLocked(k bucketKey, b *bucket, now time.Time) Usage {
	return Usage{
		Team: k.team, Model: k.model,
		TokensLastMinute: b.minute.sum(now), TokensLastHour: b.hour.sum(now),
		Month: b.month, MonthSpendUSD: b.spendUSD,
		Requests: b.requests, PromptTokens: b.promptTokens, CompletionTokens: b.completionTokens,
		Since: b.since,
	}
}

// Snapshot implements Limiter; results are sorted by team then model.
func (l *SlidingWindowLimiter) Snapshot() []Usage {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	out := make([]Usage, 0, len(l.buckets))
	for k := range l.buckets {
		out = append(out, l.usageLocked(k, l.bucket(k.team, k.model, now), now))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Team != out[j].Team {
			return out[i].Team < out[j].Team
		}
		return out[i].Model < out[j].Model
	})
	return out
}

// Reservation is an estimate debited by Reserve. Exactly one of Commit or
// Cancel should be called; later calls are no-ops.
type Reservation struct {
	l      *SlidingWindowLimiter
	key    bucketKey
	tokens int64
	cost   float64
	at     time.Time
	month  string
	done   bool
}

// Commit replaces the estimate with actual usage and counts the request.
func (r *Reservation) Commit(promptTokens, completionTokens int64, costUSD float64) {
	r.settle(promptTokens+completionTokens, costUSD, func(b *bucket) {
		b.requests++
		b.promptTokens += promptTokens
		b.completionTokens += completionTokens
	})
}

// Cancel refunds the reservation (upstream error, cache hit, ...).
func (r *Reservation) Cancel() { r.settle(0, 0, nil) }

func (r *Reservation) settle(tokens int64, cost float64, stats func(*bucket)) {
	if r == nil {
		return
	}
	l := r.l
	l.mu.Lock()
	defer l.mu.Unlock()
	if r.done {
		return
	}
	r.done = true
	now := l.now()
	b := l.bucket(r.key.team, r.key.model, now)
	delta := tokens - r.tokens
	b.minute.add(now, r.at, delta)
	b.hour.add(now, r.at, delta)
	if b.month == r.month {
		b.spendUSD += cost - r.cost
	} else {
		b.spendUSD += cost // reservation belonged to last month's budget
	}
	if b.spendUSD < 0 {
		b.spendUSD = 0
	}
	if stats != nil {
		stats(b)
	}
}

// persistedBucket is the on-disk form of monthly counters. Sliding windows
// are not persisted: they expire within an hour anyway.
type persistedBucket struct {
	Team             string    `json:"team"`
	Model            string    `json:"model"`
	Month            string    `json:"month"`
	SpendUSD         float64   `json:"spend_usd"`
	Requests         int64     `json:"requests"`
	PromptTokens     int64     `json:"prompt_tokens"`
	CompletionTokens int64     `json:"completion_tokens"`
	Since            time.Time `json:"since"`
}

// SaveState writes monthly counters as JSON so budgets survive restarts.
func (l *SlidingWindowLimiter) SaveState(w io.Writer) error {
	l.mu.Lock()
	out := make([]persistedBucket, 0, len(l.buckets))
	for k, b := range l.buckets {
		out = append(out, persistedBucket{k.team, k.model, b.month, b.spendUSD, b.requests, b.promptTokens, b.completionTokens, b.since})
	}
	l.mu.Unlock()
	return json.NewEncoder(w).Encode(out)
}

// LoadState restores counters saved by SaveState; entries from previous
// months are ignored.
func (l *SlidingWindowLimiter) LoadState(r io.Reader) error {
	var in []persistedBucket
	if err := json.NewDecoder(r).Decode(&in); err != nil {
		return fmt.Errorf("decode limiter state: %w", err)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	for _, p := range in {
		if p.Month != monthKey(now) {
			continue
		}
		b := l.bucket(p.Team, p.Model, now)
		b.spendUSD, b.requests, b.promptTokens, b.completionTokens, b.since = p.SpendUSD, p.Requests, p.PromptTokens, p.CompletionTokens, p.Since
	}
	return nil
}
