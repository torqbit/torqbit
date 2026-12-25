package gateway

import (
	"bytes"
	"encoding/json"
	"unicode/utf8"
)

// maxSSELine bounds a buffered SSE line; longer lines are skipped rather
// than buffered without limit.
const maxSSELine = 1 << 20

// StreamUsage is the token count derived from an SSE stream.
type StreamUsage struct {
	PromptTokens     int64
	CompletionTokens int64
	// FromUsage is true when the upstream sent a usage object; otherwise
	// completion tokens are estimated from streamed characters.
	FromUsage bool
	Done      bool
}

// SSECounter observes an OpenAI-style SSE stream as it is forwarded and
// counts tokens without buffering the stream. It is an io.Writer: feed it
// every byte written to the client.
type SSECounter struct {
	line     []byte
	overflow bool
	usage    *usagePayload
	chars    int
	done     bool
}

type usagePayload struct {
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
	TotalTokens      int64 `json:"total_tokens"`
}

type streamChunk struct {
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
			ToolCalls        []struct {
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
	} `json:"choices"`
	Usage *usagePayload `json:"usage"`
}

// Write implements io.Writer. It never fails.
func (c *SSECounter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			c.appendLine(p)
			break
		}
		c.appendLine(p[:i])
		c.processLine()
		p = p[i+1:]
	}
	return n, nil
}

func (c *SSECounter) appendLine(b []byte) {
	if c.overflow {
		return
	}
	if len(c.line)+len(b) > maxSSELine {
		c.overflow = true
		c.line = c.line[:0]
		return
	}
	c.line = append(c.line, b...)
}

func (c *SSECounter) processLine() {
	defer func() { c.line, c.overflow = c.line[:0], false }()
	if c.overflow {
		return
	}
	line := bytes.TrimRight(c.line, "\r")
	if !bytes.HasPrefix(line, []byte("data:")) {
		return // comments, event:, id:, blank separators
	}
	data := bytes.TrimSpace(line[len("data:"):])
	if bytes.Equal(data, []byte("[DONE]")) {
		c.done = true
		return
	}
	var ch streamChunk
	if err := json.Unmarshal(data, &ch); err != nil {
		return
	}
	if ch.Usage != nil && (ch.Usage.PromptTokens > 0 || ch.Usage.CompletionTokens > 0) {
		u := *ch.Usage
		c.usage = &u
	}
	for _, choice := range ch.Choices {
		d := choice.Delta
		c.chars += utf8.RuneCountInString(d.Content) + utf8.RuneCountInString(d.ReasoningContent)
		for _, tc := range d.ToolCalls {
			c.chars += utf8.RuneCountInString(tc.Function.Name) + utf8.RuneCountInString(tc.Function.Arguments)
		}
	}
}

// Result returns the usage. promptEstimate is used when the stream carried
// no usage object.
func (c *SSECounter) Result(promptEstimate int64) StreamUsage {
	if len(c.line) > 0 { // stream ended without a trailing newline
		c.processLine()
	}
	if c.usage != nil {
		return StreamUsage{PromptTokens: c.usage.PromptTokens, CompletionTokens: c.usage.CompletionTokens, FromUsage: true, Done: c.done}
	}
	return StreamUsage{PromptTokens: promptEstimate, CompletionTokens: EstimateTokensFromChars(c.chars), Done: c.done}
}

// EstimateTokensFromChars applies the ~4 characters per token heuristic
// for English text with BPE tokenizers.
func EstimateTokensFromChars(chars int) int64 {
	if chars <= 0 {
		return 0
	}
	return int64((chars + 3) / 4)
}

// EstimateTokens estimates the token count of s.
func EstimateTokens(s string) int64 { return EstimateTokensFromChars(utf8.RuneCountInString(s)) }
