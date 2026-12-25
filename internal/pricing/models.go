// Package pricing holds LLM token prices shared by the gateway (budget
// enforcement) and the auditor (AI spend recommendations).
//
// Prices are list prices in USD per one million tokens. They are defaults
// only: override or extend them in quotas.yaml under `model_pricing`.
package pricing

import (
	"sort"
	"strings"
	"sync"
)

// ModelPrice is the USD price per one million input and output tokens.
type ModelPrice struct {
	InputPerMTok  float64 `yaml:"input_per_mtok" json:"input_per_mtok"`
	OutputPerMTok float64 `yaml:"output_per_mtok" json:"output_per_mtok"`
}

// Cost returns the USD cost of the given token counts.
func (p ModelPrice) Cost(promptTokens, completionTokens int64) float64 {
	return float64(promptTokens)*p.InputPerMTok/1e6 + float64(completionTokens)*p.OutputPerMTok/1e6
}

// DefaultModelPrices are public list prices at time of writing. Verify them
// against your provider contract; negotiated rates are common.
var DefaultModelPrices = map[string]ModelPrice{
	"gpt-4o":                 {InputPerMTok: 2.50, OutputPerMTok: 10.00},
	"gpt-4o-mini":            {InputPerMTok: 0.15, OutputPerMTok: 0.60},
	"gpt-4.1":                {InputPerMTok: 2.00, OutputPerMTok: 8.00},
	"gpt-4.1-mini":           {InputPerMTok: 0.40, OutputPerMTok: 1.60},
	"gpt-4.1-nano":           {InputPerMTok: 0.10, OutputPerMTok: 0.40},
	"gpt-4-turbo":            {InputPerMTok: 10.00, OutputPerMTok: 30.00},
	"gpt-3.5-turbo":          {InputPerMTok: 0.50, OutputPerMTok: 1.50},
	"o3-mini":                {InputPerMTok: 1.10, OutputPerMTok: 4.40},
	"gemini-2.5-pro":         {InputPerMTok: 1.25, OutputPerMTok: 10.00},
	"gemini-2.5-flash":       {InputPerMTok: 0.30, OutputPerMTok: 2.50},
	"gemini-2.0-flash":       {InputPerMTok: 0.10, OutputPerMTok: 0.40},
	"text-embedding-3-small": {InputPerMTok: 0.02},
	"text-embedding-3-large": {InputPerMTok: 0.13},
}

// CheaperAlternatives maps an expensive model to a cheaper model that is a
// reasonable drop-in for short, simple completions.
var CheaperAlternatives = map[string]string{
	"gpt-4o":         "gpt-4o-mini",
	"gpt-4.1":        "gpt-4.1-mini",
	"gpt-4-turbo":    "gpt-4o-mini",
	"gemini-2.5-pro": "gemini-2.5-flash",
}

// Table resolves model names to prices. Lookup is exact first, then the
// longest known prefix, so "gpt-4o-mini-2024-07-18" resolves to
// "gpt-4o-mini" rather than "gpt-4o".
type Table struct {
	mu     sync.RWMutex
	prices map[string]ModelPrice
	keys   []string // sorted by length, longest first
}

// NewTable builds a table from the defaults merged with overrides.
func NewTable(overrides map[string]ModelPrice) *Table {
	t := &Table{prices: make(map[string]ModelPrice, len(DefaultModelPrices)+len(overrides))}
	for k, v := range DefaultModelPrices {
		t.prices[strings.ToLower(k)] = v
	}
	for k, v := range overrides {
		t.prices[strings.ToLower(k)] = v
	}
	t.reindex()
	return t
}

func (t *Table) reindex() {
	t.keys = t.keys[:0]
	for k := range t.prices {
		t.keys = append(t.keys, k)
	}
	sort.Slice(t.keys, func(i, j int) bool {
		if len(t.keys[i]) != len(t.keys[j]) {
			return len(t.keys[i]) > len(t.keys[j])
		}
		return t.keys[i] < t.keys[j]
	})
}

// Lookup returns the price for a model and whether it was known.
func (t *Table) Lookup(model string) (ModelPrice, bool) {
	m := strings.ToLower(model)
	t.mu.RLock()
	defer t.mu.RUnlock()
	if p, ok := t.prices[m]; ok {
		return p, true
	}
	for _, k := range t.keys {
		if strings.HasPrefix(m, k) {
			return t.prices[k], true
		}
	}
	return ModelPrice{}, false
}

// Cost is a convenience for Lookup followed by ModelPrice.Cost. Unknown
// models cost zero.
func (t *Table) Cost(model string, promptTokens, completionTokens int64) float64 {
	p, _ := t.Lookup(model)
	return p.Cost(promptTokens, completionTokens)
}
