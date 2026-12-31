package audit

import "time"

// AIUsageStat is the usage of one model through one LiteLLM key in the last
// 30 days. It never contains prompt text.
type AIUsageStat struct {
	Team             string
	Model            string
	Requests         int64
	PromptTokens     int64
	CompletionTokens int64
	CachedTokens     int64 // prompt tokens read from a cache
	CostUSD          float64
	Since            time.Time
}
