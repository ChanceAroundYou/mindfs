package proxy

import (
	"bytes"
	"encoding/json"
	"net/url"
	"strings"

	"mindfs/server/internal/agent/fold"
)

// directUsageHosts are the endpoints whose usage counters are the provider's
// own. Anything else — llmux, another gateway, anything self-hosted — may
// synthesize them, so the chip labels those rows as estimates.
var directUsageHosts = map[string]struct{}{
	"api.anthropic.com": {},
	"chatgpt.com":       {},
	"api.openai.com":    {},
}

// usageProvenance says whether a row's counters were measured by the provider
// or reported through a relay. It cannot be inferred from the counters: a relay
// can report cache writes, and the provider's own API reports none on a cold
// prefix. The host the request was forwarded to is the only honest signal.
func usageProvenance(source, upstreamBaseURL string) string {
	if source != fold.UsageSourceResponse {
		return ""
	}
	parsed, err := url.Parse(strings.TrimSpace(upstreamBaseURL))
	if err != nil {
		return ""
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "" {
		return ""
	}
	if _, direct := directUsageHosts[host]; direct {
		return fold.UsageProvenanceUpstream
	}
	return fold.UsageProvenanceRelay
}

// usageScanner reads an SSE stream as a side effect of proxying it and keeps
// the last usage block it saw. It never delays or buffers the response: the
// caller wraps the upstream body in io.TeeReader, so bytes reach the client
// while this scanner observes a copy.
//
// Anthropic reports context size in `message_start` (message.usage) and the
// final output count in `message_delta` (usage). Both shapes are accepted.
// Non-streaming JSON responses are not scanned; Claude Code always streams.
type usageScanner struct {
	interrupted bool
	terminal    bool
	pending     []byte
	maxLine     int
	totals      usageTotals
	parseFailed bool
}

// UsageEvidence preserves field presence from the wire. A cache counter of
// zero is evidence only when its JSON field was present; absent fields remain
// unobserved and cannot confirm a cold cache.
func (t usageTotals) withPresence(read, write, context bool) usageTotals {
	t.fieldsObserved = true
	t.seenRead = read
	t.seenWrite = write
	t.seenContext = context
	return t
}

type usageTotals struct {
	invalid, seenOutput      bool
	InputTokens              int
	CacheCreationInputTokens int
	CacheReadInputTokens     int
	OutputTokens             int
	Seen                     bool
	MissingReason            string
	CacheTTL                 string
	fieldsObserved           bool
	seenRead                 bool
	seenWrite                bool
	seenContext              bool
}

type usagePayload struct {
	InputTokens              *int `json:"input_tokens"`
	CacheCreationInputTokens *int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     *int `json:"cache_read_input_tokens"`
	OutputTokens             *int `json:"output_tokens"`
	InputTokensDetails       *struct {
		CachedTokens     *int `json:"cached_tokens"`
		CacheWriteTokens *int `json:"cache_write_tokens"`
	} `json:"input_tokens_details"`

	// Chat Completions (Antigravity gateway mode). `prompt_tokens` already
	// includes the cached prefix, so merge() splits it into the disjoint
	// counters the rest of the ledger expects.
	PromptTokens        *int `json:"prompt_tokens"`
	CompletionTokens    *int `json:"completion_tokens"`
	PromptTokensDetails *struct {
		CachedTokens *int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	PromptCacheOptions *struct {
		TTL string `json:"ttl"`
	} `json:"prompt_cache_options"`

	// Responses reports one input total and a details object. On the raw
	// Messages-shaped scanner these are read from Responses payloads even
	// though Responses normally goes through its dedicated fold scanner.
}

const defaultUsageLineLimit = 1 << 20 // 1 MiB

func newUsageScanner() *usageScanner {
	return &usageScanner{maxLine: defaultUsageLineLimit}
}

func (s *usageScanner) Write(p []byte) (int, error) {
	s.pending = append(s.pending, p...)
	for {
		index := bytes.IndexByte(s.pending, '\n')
		if index < 0 {
			break
		}
		s.consumeLine(s.pending[:index])
		s.pending = s.pending[index+1:]
	}
	// A single SSE line larger than the cap is not a usage event we care
	// about. Drop it rather than growing the buffer without bound.
	if len(s.pending) > s.maxLine {
		s.pending = nil
	}
	return len(p), nil
}

// The peer may disconnect after consuming the final flush but before
// accounting runs. A successful copy and a protocol terminator prove
// completion even if the downstream context is already cancelled.
func (s *usageScanner) streamInterrupted(copyErr, ctxErr error) bool {
	return copyErr != nil || (s != nil && s.interrupted) || (ctxErr != nil && (s == nil || !s.terminal))
}

func (s *usageScanner) consumeLine(line []byte) {
	line = bytes.TrimRight(line, "\r")
	if bytes.HasPrefix(line, []byte("event:")) {
		switch string(bytes.TrimSpace(line[len("event:"):])) {
		case "error", "response.failed", "response.incomplete":
			s.interrupted = true
		}
	}
	if !bytes.HasPrefix(line, []byte("data:")) {
		return
	}
	data := bytes.TrimSpace(line[len("data:"):])
	if bytes.Equal(data, []byte("[DONE]")) {
		s.terminal = true
		return
	}
	// Do not parse every output delta just to look for a TTL.
	if !bytes.Contains(data, []byte(`"usage"`)) && !bytes.Contains(data, []byte(`"prompt_cache_options"`)) &&
		!bytes.Contains(data, []byte(`"message_stop"`)) && !bytes.Contains(data, []byte(`"response.completed"`)) &&
		!bytes.Contains(data, []byte(`"error"`)) && !bytes.Contains(data, []byte(`"response.failed"`)) && !bytes.Contains(data, []byte(`"response.incomplete"`)) {
		return
	}
	var event struct {
		Type    string          `json:"type"`
		Error   json.RawMessage `json:"error"`
		Usage   *usagePayload   `json:"usage"`
		Message *struct {
			Usage *usagePayload `json:"usage"`
		} `json:"message"`
		Response *struct {
			Usage              *usagePayload `json:"usage"`
			PromptCacheOptions *struct {
				TTL string `json:"ttl"`
			} `json:"prompt_cache_options"`
		} `json:"response"`
		PromptCacheOptions *struct {
			TTL string `json:"ttl"`
		} `json:"prompt_cache_options"`
	}
	if err := json.Unmarshal(data, &event); err != nil {
		s.parseFailed = true
		s.totals = usageTotals{}
		return
	}
	if event.Type == "message_stop" || event.Type == "response.completed" {
		s.terminal = true
	}
	if event.Type == "error" || event.Type == "response.failed" || event.Type == "response.incomplete" || len(event.Error) > 0 && string(event.Error) != "null" {
		s.interrupted = true
		return
	}
	if event.Message != nil && event.Message.Usage != nil {
		s.merge(*event.Message.Usage)
	}
	if event.Usage != nil {
		s.merge(*event.Usage)
	}
	if event.Response != nil && event.Response.Usage != nil {
		s.merge(*event.Response.Usage)
	}
	if event.PromptCacheOptions != nil && event.PromptCacheOptions.TTL != "" {
		s.totals.CacheTTL = event.PromptCacheOptions.TTL
	}
	if event.Response != nil && event.Response.PromptCacheOptions != nil && event.Response.PromptCacheOptions.TTL != "" {
		s.totals.CacheTTL = event.Response.PromptCacheOptions.TTL
	}
}

func (s *usageScanner) ParseFailed() bool { return s.parseFailed }

// UsageEvidence preserves field presence from the wire. A cache counter of
// zero is evidence only when its JSON field was present; absent fields remain
// unobserved and cannot confirm a cold cache.
func (s *usageScanner) UsageEvidence() usageTotals {
	return s.totals
}

// merge keeps any non-zero field. message_delta carries only output_tokens, so
// overwriting the whole struct would erase the input counts from
// message_start.
func (s *usageScanner) merge(payload usagePayload) {
	s.totals.seenOutput = s.totals.seenOutput || payload.OutputTokens != nil || payload.CompletionTokens != nil
	for _, v := range []*int{payload.OutputTokens, payload.CompletionTokens, payload.InputTokens, payload.PromptTokens, payload.CacheReadInputTokens, payload.CacheCreationInputTokens} {
		if v != nil && *v < 0 {
			s.totals.invalid = true
		}
	}
	s.totals.Seen = true
	s.totals.fieldsObserved = true
	if payload.InputTokensDetails != nil && payload.InputTokens != nil {
		// Responses reports input_tokens as the complete context. Normalize it
		// into the same disjoint counters as Messages without inventing a
		// missing detail field.
		s.totals.seenContext = true
		s.totals.InputTokens = *payload.InputTokens
		cached, written := 0, 0
		if payload.InputTokensDetails.CachedTokens != nil {
			cached = *payload.InputTokensDetails.CachedTokens
			s.totals.CacheReadInputTokens = cached
			s.totals.seenRead = true
		}
		if payload.InputTokensDetails.CacheWriteTokens != nil {
			written = *payload.InputTokensDetails.CacheWriteTokens
			s.totals.CacheCreationInputTokens = written
			s.totals.seenWrite = true
		}
		if cached < 0 || written < 0 || cached > *payload.InputTokens || written > *payload.InputTokens-cached {
			s.totals.invalid = true
		}
		fresh := *payload.InputTokens - cached - written
		if fresh < 0 {
			fresh = 0
		}
		s.totals.InputTokens = fresh
		if payload.OutputTokens != nil {
			s.totals.OutputTokens = *payload.OutputTokens
		}
		if payload.PromptCacheOptions != nil {
			s.totals.CacheTTL = payload.PromptCacheOptions.TTL
		}
		return
	}
	if payload.InputTokens != nil {
		s.totals.InputTokens = *payload.InputTokens
		s.totals.seenContext = true
	}
	if payload.CacheCreationInputTokens != nil {
		s.totals.CacheCreationInputTokens = *payload.CacheCreationInputTokens
		s.totals.seenWrite = true
	}
	if payload.CacheReadInputTokens != nil {
		s.totals.CacheReadInputTokens = *payload.CacheReadInputTokens
		s.totals.seenRead = true
	}
	if payload.OutputTokens != nil {
		s.totals.OutputTokens = *payload.OutputTokens
	}
	// Chat Completions reports one input total that already includes the cached
	// prefix. Normalize it to the same disjoint counters Anthropic uses so the
	// rail and ledger read the same number from either wire format.
	if payload.PromptTokens != nil {
		cached := 0
		if payload.PromptTokensDetails != nil && payload.PromptTokensDetails.CachedTokens != nil {
			cached = *payload.PromptTokensDetails.CachedTokens
			s.totals.seenRead = true
		}
		if cached < 0 || cached > *payload.PromptTokens {
			s.totals.invalid = true
		}
		if cached < 0 {
			cached = 0
		}
		fresh := *payload.PromptTokens - cached
		if fresh < 0 {
			fresh = 0
		}
		s.totals.InputTokens = fresh
		s.totals.CacheCreationInputTokens = 0
		s.totals.CacheReadInputTokens = cached
		s.totals.seenContext = true
	}
	if payload.CompletionTokens != nil {
		s.totals.OutputTokens = *payload.CompletionTokens
	}
	if payload.PromptCacheOptions != nil {
		s.totals.CacheTTL = payload.PromptCacheOptions.TTL
	}
}

func (s *usageScanner) Totals() usageTotals {
	return s.totals
}

// ContextTokens is what the model actually saw on the wire: fresh input plus
// both cache paths.
func (t usageTotals) ContextTokens() int {
	return t.InputTokens + t.CacheCreationInputTokens + t.CacheReadInputTokens
}

func (t usageTotals) foldUsage() fold.Usage {
	if !t.Seen {
		return fold.Usage{Source: fold.UsageSourceMissing, RewriteTokens: -1, MissingReason: t.MissingReason}
	}
	return fold.Usage{
		ContextTokens: t.ContextTokens(),
		CacheRead:     t.CacheReadInputTokens,
		CacheWrite:    t.CacheCreationInputTokens,
		Output:        t.OutputTokens,
		RewriteTokens: t.InputTokens + t.CacheCreationInputTokens,
		Source:        fold.UsageSourceResponse,
	}
}

// foldUsageTotals maps the kernel's neutral accounting onto the
// Messages-shaped counters the calibration pair stores.
//
// Messages reports three disjoint counters; Responses reports one input total
// that already includes the cache. Splitting it back out (fresh = total −
// cached − cache write) keeps ContextTokens() — the number the rail and the
// cold-cache rule read — equal to the upstream's input_tokens. A missing
// sample stays missing instead of arriving as a real zero.
func foldUsageTotals(usage fold.Usage) usageTotals {
	if usage.Source != fold.UsageSourceResponse {
		result := usageTotals{MissingReason: usage.MissingReason}
		return result
	}
	cached, written := usage.CacheRead, usage.CacheWrite
	if cached < 0 {
		cached = 0
	}
	if written < 0 {
		written = 0
	}
	fresh := usage.ContextTokens - cached - written
	if fresh < 0 {
		fresh = 0
	}
	return usageTotals{
		InputTokens:              fresh,
		CacheCreationInputTokens: written,
		CacheReadInputTokens:     cached,
		OutputTokens:             usage.Output,
		Seen:                     true,
	}
}
