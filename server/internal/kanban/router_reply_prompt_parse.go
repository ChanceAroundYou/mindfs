package kanban

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

func readPromptLine(raw string, pos int) (string, int) {
	if pos >= len(raw) {
		return "", pos
	}
	end := strings.IndexByte(raw[pos:], '\n')
	if end < 0 {
		return raw[pos:], len(raw)
	}
	return raw[pos : pos+end], pos + end + 1
}

// parsePromptHeaderLine 解析 `【label｜key=value｜...】`。
func parsePromptHeaderLine(line string) (label string, attrs map[string]string, ok bool) {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "【") || !strings.HasSuffix(line, "】") {
		return "", nil, false
	}
	inner := strings.TrimSuffix(strings.TrimPrefix(line, "【"), "】")
	parts := strings.Split(inner, "｜")
	if len(parts) == 0 || strings.TrimSpace(parts[0]) == "" {
		return "", nil, false
	}
	label = strings.TrimSpace(parts[0])
	attrs = make(map[string]string, len(parts)-1)
	for _, token := range parts[1:] {
		for _, field := range strings.Fields(token) {
			key, value, found := strings.Cut(field, "=")
			if !found || key == "" {
				continue
			}
			attrs[key] = routerPromptMetaDecode(value)
		}
	}
	return label, attrs, true
}

func readPromptFramedBody(raw string, pos int, attrs map[string]string) (string, int, error) {
	length, err := strconv.Atoi(attrs["bytes"])
	if err != nil || length < 0 {
		return "", pos, fmt.Errorf("router prompt: invalid framed length %q", attrs["bytes"])
	}
	if pos+length > len(raw) {
		return "", pos, fmt.Errorf("router prompt: framed body truncated (want %d bytes)", length)
	}
	body := raw[pos : pos+length]
	pos += length
	if pos < len(raw) && raw[pos] == '\n' {
		pos++
	}
	if want := strings.TrimSpace(attrs["sha256"]); want != "" {
		sum := sha256.Sum256([]byte(body))
		if got := hex.EncodeToString(sum[:]); !strings.EqualFold(got, want) {
			return "", pos, fmt.Errorf("router prompt: framed body digest mismatch")
		}
	}
	return body, pos, nil
}

// ParseRouterPromptEnvelope 解析版本化封套并校验每段原文的长度与 sha256。
func ParseRouterPromptEnvelope(raw string) (RouterPromptEnvelope, error) {
	env := RouterPromptEnvelope{Version: 2}
	first, pos := readPromptLine(raw, 0)
	if strings.TrimSpace(first) != routerPromptEnvelopeMagic {
		return env, fmt.Errorf("router prompt: missing envelope header")
	}
	for pos < len(raw) {
		line, next := readPromptLine(raw, pos)
		if strings.TrimSpace(line) == "" {
			pos = next
			continue
		}
		if !strings.HasPrefix(strings.TrimSpace(line), "【") {
			key, value, found := strings.Cut(strings.TrimSpace(line), "=")
			if found {
				applyPromptMetaLine(&env, key, routerPromptMetaDecode(value))
			}
			pos = next
			continue
		}
		label, attrs, ok := parsePromptHeaderLine(line)
		if !ok {
			return env, fmt.Errorf("router prompt: malformed header line %q", line)
		}
		if label == "当前用户输入" && attrs["segments"] != "" {
			body, after, err := readPromptSegmentedInput(raw, next, attrs)
			if err != nil {
				return env, err
			}
			env.RawInput = body
			pos = after
			continue
		}
		if label == "当前用户输入分段" {
			return env, fmt.Errorf("router prompt: unexpected input segment header")
		}
		body, after, err := readPromptFramedBody(raw, next, attrs)
		if err != nil {
			return env, err
		}
		applyPromptBlock(&env, label, attrs, body)
		pos = after
	}
	return env, nil
}

func applyPromptMetaLine(env *RouterPromptEnvelope, key, value string) {
	switch key {
	case "kind":
		env.Kind = RouterPromptKind(value)
	case "message_id":
		env.MessageID = value
	case "turn_id":
		env.TurnID = value
	case "reply_id":
		env.ReplyID = value
	case "reply_to_id":
		env.ReplyToID = value
	case "source":
		env.Source = value
	case "origin":
		env.Origin = value
	case "timeline":
		env.Timeline = value
	case "order":
		env.Order, _ = strconv.ParseInt(value, 10, 64)
	}
}

func readPromptSegmentedInput(raw string, pos int, attrs map[string]string) (string, int, error) {
	total, err := strconv.Atoi(attrs["total_bytes"])
	if err != nil || total < 0 {
		return "", pos, fmt.Errorf("router prompt: invalid total_bytes")
	}
	count, err := strconv.Atoi(attrs["segments"])
	if err != nil || count <= 0 {
		return "", pos, fmt.Errorf("router prompt: invalid segments count")
	}
	var b strings.Builder
	offset := 0
	for i := 1; i <= count; i++ {
		line, next := readPromptLine(raw, pos)
		label, segAttrs, ok := parsePromptHeaderLine(line)
		if !ok || label != "当前用户输入分段" {
			return "", pos, fmt.Errorf("router prompt: missing segment %d/%d", i, count)
		}
		if index, _ := strconv.Atoi(segAttrs["index"]); index != i {
			return "", pos, fmt.Errorf("router prompt: segment order %d, want %d", index, i)
		}
		if gotOffset, _ := strconv.Atoi(segAttrs["offset"]); gotOffset != offset {
			return "", pos, fmt.Errorf("router prompt: segment offset %d, want %d", gotOffset, offset)
		}
		body, after, err := readPromptFramedBody(raw, next, segAttrs)
		if err != nil {
			return "", pos, err
		}
		b.WriteString(body)
		offset += len(body)
		pos = after
	}
	result := b.String()
	if len(result) != total {
		return "", pos, fmt.Errorf("router prompt: reconstructed bytes %d, want %d", len(result), total)
	}
	if want := strings.TrimSpace(attrs["total_sha256"]); want != "" {
		sum := sha256.Sum256([]byte(result))
		if got := hex.EncodeToString(sum[:]); !strings.EqualFold(got, want) {
			return "", pos, fmt.Errorf("router prompt: reconstructed digest mismatch")
		}
	}
	return result, pos, nil
}

func applyPromptBlock(env *RouterPromptEnvelope, label string, attrs map[string]string, body string) {
	switch label {
	case "当前用户输入":
		env.RawInput = body
	case "附件引用":
		var attachments []ProjectDialogAttachment
		if err := json.Unmarshal([]byte(body), &attachments); err == nil {
			env.Attachments = attachments
		}
	case "用户选择数据":
		env.SelectionData = body
	case "来源背景":
		bg := RouterPromptBackground{
			Source: attrs["source"], Origin: attrs["origin"],
			Timeline: attrs["timeline"], Ref: attrs["ref"], Body: body,
		}
		if attrs["order"] != "" {
			bg.Order, _ = strconv.ParseInt(attrs["order"], 10, 64)
		}
		env.Backgrounds = append(env.Backgrounds, bg)
	case "业务开场":
		env.BusinessOpening = body
	case "技术重建":
		env.TechnicalRebuild = body
	case "当前现场":
		env.CurrentScene = body
	case "事件通知":
		env.EventNotice = body
	}
}
