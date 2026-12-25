package gateway

import (
	"bytes"
	"sync"
	"testing"
	"time"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newTestLimiter(start time.Time) (*SlidingWindowLimiter, *fakeClock) {
	clk := &fakeClock{t: start}
	l := NewSlidingWindowLimiter()
	l.SetClock(clk.Now)
	return l, clk
}

var t0 = time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)

func TestTPMAllowsUpToLimitThenRejects(t *testing.T) {
	l, _ := newTestLimiter(t0)
	lim := Limits{TPM: 1000}
	for i := 0; i < 10; i++ {
		if _, d := l.Reserve("a", "m", lim, 100, 0); !d.Allowed {
			t.Fatalf("request %d rejected early: %+v", i, d)
		}
	}
	_, d := l.Reserve("a", "m", lim, 1, 0)
	if d.Allowed || d.Limit != LimitTPM {
		t.Fatalf("expected TPM rejection, got %+v", d)
	}
	if d.Used != 1000 || d.Max != 1000 {
		t.Fatalf("decision used/max = %v/%v", d.Used, d.Max)
	}
	if d.RetryAfter <= 0 || d.RetryAfter > time.Minute {
		t.Fatalf("retry-after %v out of range", d.RetryAfter)
	}
}

func TestTPMWindowSlides(t *testing.T) {
	l, clk := newTestLimiter(t0)
	lim := Limits{TPM: 1000}
	l.Reserve("a", "m", lim, 600, 0) // t=0
	clk.Advance(30 * time.Second)
	l.Reserve("a", "m", lim, 400, 0) // t=30s, window full
	if _, d := l.Reserve("a", "m", lim, 100, 0); d.Allowed {
		t.Fatal("window should be full at t=30s")
	}
	// At t=61s the first 600 tokens have left the window; 400 remain.
	clk.Advance(31 * time.Second)
	if _, d := l.Reserve("a", "m", lim, 600, 0); !d.Allowed {
		t.Fatalf("expected capacity after slide, got %+v", d)
	}
	if got := l.Usage("a", "m").TokensLastMinute; got != 1000 {
		t.Fatalf("tokens last minute = %d, want 1000", got)
	}
	// At t=91s the 400 from t=30s also expired.
	clk.Advance(30 * time.Second)
	if got := l.Usage("a", "m").TokensLastMinute; got != 600 {
		t.Fatalf("tokens last minute = %d, want 600", got)
	}
}

func TestRetryAfterPointsAtExpiry(t *testing.T) {
	l, clk := newTestLimiter(t0)
	lim := Limits{TPM: 100}
	l.Reserve("a", "m", lim, 100, 0)
	clk.Advance(20 * time.Second)
	_, d := l.Reserve("a", "m", lim, 50, 0)
	if d.Allowed {
		t.Fatal("expected rejection")
	}
	if d.RetryAfter < 39*time.Second || d.RetryAfter > 41*time.Second {
		t.Fatalf("retry-after = %v, want ~40s", d.RetryAfter)
	}
}

func TestTPHIndependentOfTPM(t *testing.T) {
	l, clk := newTestLimiter(t0)
	lim := Limits{TPM: 1000, TPH: 2500}
	for i := 0; i < 2; i++ {
		if _, d := l.Reserve("a", "m", lim, 1000, 0); !d.Allowed {
			t.Fatalf("minute %d rejected: %+v", i, d)
		}
		clk.Advance(61 * time.Second)
	}
	_, d := l.Reserve("a", "m", lim, 1000, 0)
	if d.Allowed || d.Limit != LimitTPH {
		t.Fatalf("expected TPH rejection, got %+v", d)
	}
	clk.Advance(time.Hour)
	if _, d := l.Reserve("a", "m", lim, 1000, 0); !d.Allowed {
		t.Fatalf("expected TPH capacity after an hour, got %+v", d)
	}
}

func TestMonthlyBudgetAndRollover(t *testing.T) {
	l, clk := newTestLimiter(time.Date(2026, 1, 31, 23, 0, 0, 0, time.UTC))
	lim := Limits{MonthlyBudgetUSD: 10}
	r, d := l.Reserve("a", "m", lim, 10, 1)
	if !d.Allowed {
		t.Fatal(d)
	}
	r.Commit(5, 5, 9.5) // actual cost
	_, d = l.Reserve("a", "m", lim, 10, 1)
	if d.Allowed || d.Limit != LimitBudget {
		t.Fatalf("expected budget rejection, got %+v", d)
	}
	if d.RetryAfter != time.Hour {
		t.Fatalf("budget retry-after = %v, want 1h until month end", d.RetryAfter)
	}
	clk.Advance(2 * time.Hour) // February
	if _, d := l.Reserve("a", "m", lim, 10, 1); !d.Allowed {
		t.Fatalf("budget should reset in a new month, got %+v", d)
	}
}

func TestCommitAdjustsEstimate(t *testing.T) {
	l, _ := newTestLimiter(t0)
	lim := Limits{TPM: 1000}
	r, _ := l.Reserve("a", "m", lim, 100, 0.1)
	r.Commit(100, 400, 0.3)
	u := l.Usage("a", "m")
	if u.TokensLastMinute != 500 || u.Requests != 1 || u.PromptTokens != 100 || u.CompletionTokens != 400 {
		t.Fatalf("usage after commit = %+v", u)
	}
	if u.MonthSpendUSD < 0.2999 || u.MonthSpendUSD > 0.3001 {
		t.Fatalf("spend = %v, want 0.3", u.MonthSpendUSD)
	}
	r.Commit(1000, 1000, 5) // second commit is a no-op
	if got := l.Usage("a", "m").TokensLastMinute; got != 500 {
		t.Fatalf("double commit changed usage: %d", got)
	}
}

func TestCancelRefunds(t *testing.T) {
	l, _ := newTestLimiter(t0)
	r, _ := l.Reserve("a", "m", Limits{TPM: 100}, 100, 1)
	r.Cancel()
	u := l.Usage("a", "m")
	if u.TokensLastMinute != 0 || u.MonthSpendUSD != 0 || u.Requests != 0 {
		t.Fatalf("cancel did not refund: %+v", u)
	}
}

func TestLateCommitAfterSlotExpiry(t *testing.T) {
	l, clk := newTestLimiter(t0)
	r, _ := l.Reserve("a", "m", Limits{}, 100, 0)
	clk.Advance(2 * time.Minute) // long stream
	r.Commit(100, 900, 0)
	// The 100 estimated tokens expired; the +900 delta lands in the current slot.
	if got := l.Usage("a", "m").TokensLastMinute; got != 900 {
		t.Fatalf("tokens last minute = %d, want 900", got)
	}
}

func TestTeamsAndModelsAreIsolated(t *testing.T) {
	l, _ := newTestLimiter(t0)
	lim := Limits{TPM: 100}
	l.Reserve("a", "m1", lim, 100, 0)
	if _, d := l.Reserve("a", "m2", lim, 100, 0); !d.Allowed {
		t.Fatal("other model should be independent")
	}
	if _, d := l.Reserve("b", "m1", lim, 100, 0); !d.Allowed {
		t.Fatal("other team should be independent")
	}
}

func TestConcurrentReservationsNeverExceedLimit(t *testing.T) {
	l := NewSlidingWindowLimiter()
	lim := Limits{TPM: 10_000}
	var wg sync.WaitGroup
	var mu sync.Mutex
	allowed := 0
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, d := l.Reserve("a", "m", lim, 100, 0); d.Allowed {
				mu.Lock()
				allowed++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if allowed != 100 {
		t.Fatalf("allowed %d requests of 100 tokens under a 10k TPM limit, want exactly 100", allowed)
	}
}

func TestStateRoundTrip(t *testing.T) {
	l, _ := newTestLimiter(t0)
	r, _ := l.Reserve("a", "m", Limits{}, 10, 0)
	r.Commit(10, 20, 1.25)
	var buf bytes.Buffer
	if err := l.SaveState(&buf); err != nil {
		t.Fatal(err)
	}
	l2, _ := newTestLimiter(t0.Add(time.Hour))
	if err := l2.LoadState(&buf); err != nil {
		t.Fatal(err)
	}
	u := l2.Usage("a", "m")
	if u.MonthSpendUSD != 1.25 || u.Requests != 1 || u.CompletionTokens != 20 {
		t.Fatalf("restored usage = %+v", u)
	}
}
