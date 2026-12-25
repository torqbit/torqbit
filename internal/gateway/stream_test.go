package gateway

import "testing"

const sseWithUsage = "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n" +
	"data: {\"choices\":[{\"delta\":{\"content\":\"Hello\"}}]}\n\n" +
	"data: {\"choices\":[{\"delta\":{\"content\":\" world\"}}]}\n\n" +
	"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":3,\"total_tokens\":15}}\n\n" +
	"data: [DONE]\n\n"

func TestSSECounterUsesUsageChunk(t *testing.T) {
	var c SSECounter
	_, _ = c.Write([]byte(sseWithUsage))
	u := c.Result(999)
	if !u.FromUsage || u.PromptTokens != 12 || u.CompletionTokens != 3 || !u.Done {
		t.Fatalf("got %+v", u)
	}
}

func TestSSECounterHandlesArbitraryChunkBoundaries(t *testing.T) {
	for size := 1; size < 40; size++ {
		var c SSECounter
		b := []byte(sseWithUsage)
		for len(b) > 0 {
			n := min(size, len(b))
			_, _ = c.Write(b[:n])
			b = b[n:]
		}
		if u := c.Result(0); !u.FromUsage || u.CompletionTokens != 3 {
			t.Fatalf("chunk size %d: got %+v", size, u)
		}
	}
}

func TestSSECounterEstimatesWithoutUsage(t *testing.T) {
	var c SSECounter
	_, _ = c.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"abcdefgh\"}}]}\r\n\r\n" +
		"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"function\":{\"arguments\":\"{\\\"q\\\":1}\"}}]}}]}\n\n" +
		": keep-alive comment\n\n" +
		"data: [DONE]\n"))
	u := c.Result(42)
	// 8 content chars + 7 argument chars = 15 chars -> 4 tokens
	if u.FromUsage || u.PromptTokens != 42 || u.CompletionTokens != 4 {
		t.Fatalf("got %+v", u)
	}
}

func TestSSECounterSkipsOversizedLines(t *testing.T) {
	var c SSECounter
	big := make([]byte, maxSSELine+10)
	for i := range big {
		big[i] = 'x'
	}
	_, _ = c.Write([]byte("data: "))
	_, _ = c.Write(big)
	_, _ = c.Write([]byte("\n" + sseWithUsage))
	if u := c.Result(0); !u.FromUsage || u.CompletionTokens != 3 {
		t.Fatalf("counter should recover after an oversized line: %+v", u)
	}
}

func TestEstimateTokens(t *testing.T) {
	cases := map[string]int64{"": 0, "a": 1, "abcd": 1, "abcde": 2, "héllo wörld!": 3}
	for in, want := range cases {
		if got := EstimateTokens(in); got != want {
			t.Errorf("EstimateTokens(%q) = %d, want %d", in, got, want)
		}
	}
}
