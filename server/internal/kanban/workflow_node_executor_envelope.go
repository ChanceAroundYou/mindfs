package kanban

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// ParseWorkflowNodeEnvelope parses the Router result normalizer's JSON answer
// (outcome/output/reason). It is not sent to workers: an Agent node replies in
// natural language, and the Router layer converts that text before it reaches
// the engine. Anything other than a valid envelope is rejected here; callers
// decide whether to fall back to the raw text.
//
// 宽松只针对「envelope 外面包了什么」：真实回复会带解释文字、markdown 代码块，
// 甚至因为本机 Stop hook 追加一段而出现多个 JSON 对象。这里扫描出所有 JSON
// 对象，取最后一个通过严格校验的 envelope；schema（字段白名单、outcome 枚举、
// blocked/silent 必须带 reason）一点不放宽。
func ParseWorkflowNodeEnvelope(text string) (WorkflowNodeResult, error) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return WorkflowNodeResult{}, errors.New("workflow node output is empty; JSON envelope required")
	}
	candidates := extractJSONObjects(trimmed)
	if len(candidates) == 0 {
		return WorkflowNodeResult{}, errors.New("workflow node output is not a JSON envelope: no JSON object found")
	}
	var lastErr error
	for i := len(candidates) - 1; i >= 0; i-- {
		result, err := parseWorkflowNodeEnvelopeObject(candidates[i])
		if err == nil {
			return result, nil
		}
		if lastErr == nil {
			lastErr = err
		}
	}
	return WorkflowNodeResult{}, lastErr
}

// parseWorkflowNodeEnvelopeObject is the strict single-object parser.
func parseWorkflowNodeEnvelopeObject(raw string) (WorkflowNodeResult, error) {
	var envelope struct {
		Outcome string         `json:"outcome"`
		Output  map[string]any `json:"output"`
		Reason  string         `json:"reason"`
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&envelope); err != nil {
		return WorkflowNodeResult{}, fmt.Errorf("workflow node output is not a JSON envelope: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return WorkflowNodeResult{}, errors.New("workflow node output has trailing data after JSON envelope")
	}
	outcome := WorkflowNodeOutcome(strings.TrimSpace(envelope.Outcome))
	switch outcome {
	case WorkflowNodeDone:
	case WorkflowNodeBlocked, WorkflowNodeSilent:
		if strings.TrimSpace(envelope.Reason) == "" {
			return WorkflowNodeResult{}, fmt.Errorf("workflow node outcome %q requires a reason", outcome)
		}
	default:
		return WorkflowNodeResult{}, fmt.Errorf("workflow node outcome %q is invalid", envelope.Outcome)
	}
	if envelope.Output == nil {
		envelope.Output = map[string]any{}
	}
	return WorkflowNodeResult{Outcome: outcome, Output: envelope.Output, Reason: strings.TrimSpace(envelope.Reason)}, nil
}

// extractJSONObjects returns every balanced top-level {...} substring, in text
// order. Braces inside JSON strings (including escaped quotes) do not count, and
// a nested object is not emitted separately from its enclosing one.
func extractJSONObjects(text string) []string {
	var out []string
	for i := 0; i < len(text); i++ {
		if text[i] != '{' {
			continue
		}
		end, ok := scanJSONObjectEnd(text, i)
		if !ok {
			continue
		}
		out = append(out, text[i:end+1])
		i = end
	}
	return out
}

func scanJSONObjectEnd(text string, start int) (int, bool) {
	depth := 0
	inString := false
	escaped := false
	for i := start; i < len(text); i++ {
		ch := text[i]
		if inString {
			switch {
			case escaped:
				escaped = false
			case ch == '\\':
				escaped = true
			case ch == '"':
				inString = false
			}
			continue
		}
		switch ch {
		case '"':
			inString = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i, true
			}
		}
	}
	return 0, false
}
