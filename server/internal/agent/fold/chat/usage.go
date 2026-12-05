package chat

import (
	"encoding/json"

	"mindfs/server/internal/agent/fold"
)

// usagePayload is the token accounting of a Chat Completions response.
// `prompt_tokens` includes cached input, so normalize() splits it back out to
// match the kernel's disjoint counters.
type usagePayload struct {
	PromptTokens        int `json:"prompt_tokens"`
	CompletionTokens    int `json:"completion_tokens"`
	TotalTokens         int `json:"total_tokens"`
	PromptTokensDetails *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
}

type usageEnvelope struct {
	Usage *usagePayload `json:"usage"`
}

func (p usagePayload) normalize() fold.Usage {
	cached := 0
	if p.PromptTokensDetails != nil {
		cached = p.PromptTokensDetails.CachedTokens
	}
	if cached < 0 {
		cached = 0
	}
	fresh := p.PromptTokens - cached
	if fresh < 0 {
		fresh = 0
	}
	return fold.Usage{
		ContextTokens: p.PromptTokens,
		CacheRead:     cached,
		Output:        p.CompletionTokens,
		RewriteTokens: fresh,
		Source:        fold.UsageSourceResponse,
	}
}

// Usage extracts the response's usage block. A response without one reports
// false rather than a zero-cost turn.
func (Adapter) Usage(resp []byte) (fold.Usage, bool) {
	var env usageEnvelope
	if err := json.Unmarshal(resp, &env); err != nil || env.Usage == nil {
		return fold.Usage{}, false
	}
	return env.Usage.normalize(), true
}

// Guard never blocks. The Anthropic guard protects preserved-thinking blocks
// that a rewrite would invalidate; this adapter only replaces tool result
// content and never touches assistant reasoning or call arguments.
func (Adapter) Guard(string, fold.Config) fold.GuardVerdict { return fold.GuardVerdict{} }
