package pricing

import "testing"

func TestLookupPrefersLongestPrefix(t *testing.T) {
	tb := NewTable(nil)
	p, ok := tb.Lookup("gpt-4o-mini-2024-07-18")
	if !ok || p != DefaultModelPrices["gpt-4o-mini"] {
		t.Fatalf("got %+v", p)
	}
	p, _ = tb.Lookup("GPT-4o-2024-08-06")
	if p != DefaultModelPrices["gpt-4o"] {
		t.Fatalf("got %+v", p)
	}
	if _, ok := tb.Lookup("my-custom-model"); ok {
		t.Fatal("unknown model should not resolve")
	}
}

func TestOverridesAndCost(t *testing.T) {
	tb := NewTable(map[string]ModelPrice{"gpt-4o": {InputPerMTok: 1, OutputPerMTok: 2}, "custom": {InputPerMTok: 3}})
	if c := tb.Cost("gpt-4o", 1_000_000, 500_000); c != 2 {
		t.Fatalf("cost = %v, want 2", c)
	}
	if c := tb.Cost("custom", 2_000_000, 0); c != 6 {
		t.Fatalf("cost = %v, want 6", c)
	}
	if c := tb.Cost("unknown", 1_000_000, 1_000_000); c != 0 {
		t.Fatalf("unknown model cost = %v", c)
	}
}
