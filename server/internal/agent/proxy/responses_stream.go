package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

// responsesStream accepts only complete SSE events and keeps bounded state.
type responsesStream struct {
	line, data                                                                  []byte
	event                                                                       string
	dropping, dropLine, oversize, malformed, failed, terminal, missing, invalid bool
	totals                                                                      usageTotals
}

func newResponsesStream() *responsesStream { return &responsesStream{} }
func (s *responsesStream) Write(p []byte) (int, error) {
	for _, b := range p {
		if b != '\n' {
			if s.dropping && b != '\r' {
				s.dropLine = true
			}
			if !s.dropping {
				s.line = append(s.line, b)
				if len(s.line)+len(s.data) > defaultUsageLineLimit {
					s.line = nil
					s.data = nil
					s.dropping = true
					s.dropLine = true
					s.oversize = true
				}
			}
			continue
		}
		line := bytes.TrimSuffix(s.line, []byte{'\r'})
		s.line = nil
		if s.dropping { // Track only whether the line was empty while dropping.
			// An oversized line itself is nonempty; subsequent blank line ends event.
			if s.dropLine {
				s.dropLine = false
			} else if len(line) == 0 {
				s.dropping = false
				s.event = ""
			}
			continue
		}
		if len(line) == 0 {
			s.consume()
			s.data = nil
			s.event = ""
			continue
		}
		if bytes.HasPrefix(line, []byte("data:")) {
			v := line[5:]
			if len(v) > 0 && v[0] == ' ' {
				v = v[1:]
			}
			if len(s.data) > 0 {
				s.data = append(s.data, '\n')
			}
			s.data = append(s.data, v...)
		}
		if bytes.HasPrefix(line, []byte("event:")) {
			name := string(bytes.TrimSpace(line[6:]))
			if s.event != "" && s.event != name {
				s.malformed = true
			}
			s.event = name
		}
	}
	return len(p), nil
}
func (s *responsesStream) consume() {
	if s.event == "error" || s.event == "response.failed" || s.event == "response.incomplete" {
		s.failed = true
	}
	if len(s.data) == 0 || bytes.Equal(s.data, []byte("[DONE]")) {
		return
	}
	type cacheOptions struct {
		TTL string `json:"ttl"`
	}
	var e struct {
		Status   string          `json:"status"`
		Options  *cacheOptions   `json:"prompt_cache_options"`
		Type     string          `json:"type"`
		Error    json.RawMessage `json:"error"`
		Response *struct {
			Options *cacheOptions   `json:"prompt_cache_options"`
			Status  string          `json:"status"`
			Error   json.RawMessage `json:"error"`
			Usage   json.RawMessage `json:"usage"`
		} `json:"response"`
	}
	if json.Unmarshal(s.data, &e) != nil || !uniqueValidatedJSON(s.data) {
		s.malformed = true
		return
	}
	if e.Type == "error" || e.Type == "response.failed" || e.Type == "response.incomplete" || nonNull(e.Error) || (e.Response != nil && (nonNull(e.Response.Error) || e.Response.Status == "failed" || e.Response.Status == "incomplete")) {
		s.failed = true
	}
	if s.event != "" && s.event != "message" && e.Type != "" && s.event != e.Type {
		s.malformed = true
	}
	if s.event == "response.completed" && e.Type == "" {
		e.Type = s.event
	}
	if e.Type != "response.completed" {
		return
	}
	if s.terminal {
		s.malformed = true
		return
	}
	s.terminal = true
	if e.Response == nil || (e.Status != "" && e.Status != "completed") || (e.Response.Status != "" && e.Response.Status != "completed") {
		s.failed = true
		return
	}
	if len(e.Response.Usage) == 0 || bytes.Equal(bytes.TrimSpace(e.Response.Usage), []byte("null")) {
		s.missing = true
		return
	}
	var u usagePayload
	if json.Unmarshal(e.Response.Usage, &u) != nil || u.InputTokens == nil {
		s.invalid = true
		return
	}
	// Responses input is inclusive of cache counters; missing fields stay absent.
	read, write := 0, 0
	if u.InputTokensDetails != nil {
		if u.InputTokensDetails.CachedTokens != nil {
			read = *u.InputTokensDetails.CachedTokens
			s.totals.seenRead = true
		}
		if u.InputTokensDetails.CacheWriteTokens != nil {
			write = *u.InputTokensDetails.CacheWriteTokens
			s.totals.seenWrite = true
		}
	}
	if u.CacheReadInputTokens != nil {
		if s.totals.seenRead && read != *u.CacheReadInputTokens {
			s.invalid = true
			return
		}
		read = *u.CacheReadInputTokens
		s.totals.seenRead = true
	}
	if u.CacheCreationInputTokens != nil {
		if s.totals.seenWrite && write != *u.CacheCreationInputTokens {
			s.invalid = true
			return
		}
		write = *u.CacheCreationInputTokens
		s.totals.seenWrite = true
	}
	if *u.InputTokens < 0 || read < 0 || write < 0 || read > *u.InputTokens || write > *u.InputTokens-read || (u.OutputTokens != nil && *u.OutputTokens < 0) {
		s.invalid = true
		return
	}
	if e.Options != nil {
		s.totals.CacheTTL = e.Options.TTL
	}
	if e.Response.Options != nil && e.Response.Options.TTL != "" {
		s.totals.CacheTTL = e.Response.Options.TTL
	}
	if u.PromptCacheOptions != nil && u.PromptCacheOptions.TTL != "" {
		s.totals.CacheTTL = u.PromptCacheOptions.TTL
	}
	s.totals.Seen = true
	s.totals.fieldsObserved = true
	s.totals.seenContext = true
	s.totals.InputTokens = *u.InputTokens - read - write
	s.totals.CacheReadInputTokens = read
	s.totals.CacheCreationInputTokens = write
	if u.OutputTokens != nil {
		s.totals.OutputTokens = *u.OutputTokens
		s.totals.seenOutput = true
	}
}

func nonNull(v json.RawMessage) bool {
	return len(v) > 0 && !bytes.Equal(bytes.TrimSpace(v), []byte("null"))
}
func (s *responsesStream) result(readErr error, writeErr, dataWithErr bool) (string, usageTotals) {
	missing := usageTotals{MissingReason: "interrupted"}
	switch {
	case writeErr:
		return "write_error", missing
	case s.oversize:
		return "oversize", missing
	case s.malformed || s.event != "" || len(s.line) > 0 || len(s.data) > 0 || s.dropping:
		return "malformed", missing
	case s.failed:
		return "upstream_failed", missing
	case readErr != nil && readErr != io.EOF && !(readErr == context.Canceled && !dataWithErr && s.terminal):
		if errors.Is(readErr, context.Canceled) {
			return "canceled", missing
		}
		return "read_error", missing
	case !s.terminal:
		return "missing_terminal", missing
	case s.missing:
		return "missing_usage", missing
	case s.invalid:
		return "invalid_usage", missing
	case readErr == context.Canceled:
		return "complete_read_canceled", s.totals
	default:
		return "complete", s.totals
	}
}

// copyResponses records a terminal only after its entire block is written.
func copyResponses(w http.ResponseWriter, r io.Reader, s *responsesStream) (error, bool, bool) {
	buf := make([]byte, 32*1024)
	for {
		n, re := r.Read(buf)
		if n > 0 {
			nw, we := w.Write(buf[:n])
			if we != nil || nw != n {
				return re, true, re != nil
			}
			if err := http.NewResponseController(w).Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
				return re, true, re != nil
			}
			if s != nil {
				_, _ = s.Write(buf[:n])
			}
		}
		if re != nil {
			return re, false, n > 0
		}
	}
}

// Duplicate JSON members are ambiguous even if the decoder chooses one value.
func uniqueJSON(data []byte) bool {
	d := json.NewDecoder(bytes.NewReader(data))
	var value func() bool
	value = func() bool {
		tok, err := d.Token()
		if err != nil {
			return false
		}
		delim, ok := tok.(json.Delim)
		if !ok {
			return true
		}
		switch delim {
		case '{':
			seen := map[string]bool{}
			for d.More() {
				k, err := d.Token()
				if err != nil {
					return false
				}
				name, ok := k.(string)
				name = strings.ToLower(name)
				if !ok || seen[name] {
					return false
				}
				seen[name] = true
				if !value() {
					return false
				}
			}
			end, err := d.Token()
			return err == nil && end == json.Delim('}')
		case '[':
			for d.More() {
				if !value() {
					return false
				}
			}
			end, err := d.Token()
			return err == nil && end == json.Delim(']')
		}
		return false
	}
	if !value() {
		return false
	}
	_, err := d.Token()
	return err == io.EOF
}
