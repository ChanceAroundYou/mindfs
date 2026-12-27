package proxy

import (
	"encoding/json"
	"mindfs/server/internal/agent/fold"
	"strings"
)

// Read only the host's system text, without decoding large tool outputs.
// Duplicate routing fields are ambiguous even if one value is valid.
func antigravityConversationID(body []byte) string {
	if !json.Valid(body) {
		return ""
	}
	messages := uniqueField(body, "messages")
	var id string
	err := eachItem(messages, func(msg []byte) error {
		role := uniqueField(msg, "role")
		if role == nil {
			return fold.ErrScanMalformed
		}
		if string(role) != `"system"` {
			return nil
		}
		content := uniqueField(msg, "content")
		if len(content) == 0 {
			return fold.ErrScanMalformed
		}
		inspect := func(raw []byte) error {
			var text string
			if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &text) != nil {
				return fold.ErrScanMalformed
			}
			for _, line := range strings.Split(text, "\n") {
				line = strings.TrimSpace(line)
				if !strings.HasPrefix(line, "Conversation ID:") {
					continue
				}
				value, ok := strings.CutPrefix(line, antigravityConversationMarker)
				if !ok || id != "" || !validConversationID(value) {
					return fold.ErrScanMalformed
				}
				id = value
			}
			return nil
		}
		if content[0] == '"' {
			return inspect(content)
		}
		return eachItem(content, func(block []byte) error {
			kind := uniqueField(block, "type")
			if len(kind) > 0 && string(kind) != `"text"` {
				return fold.ErrScanMalformed
			}
			return inspect(uniqueField(block, "text"))
		})
	})
	if err != nil {
		return ""
	}
	return id
}

func eachItem(raw []byte, visit func([]byte) error) error {
	if len(raw) == 0 || raw[0] != '[' {
		return fold.ErrScanMalformed
	}
	return fold.ScanEachElement(raw, 0, func(a, b int) error { return visit(raw[a:b]) })
}

func uniqueField(obj []byte, field string) []byte {
	open := fold.ScanSkipSpace(obj, 0)
	if open >= len(obj) || obj[open] != '{' {
		return nil
	}
	var result []byte
	err := fold.ScanEachMember(obj, open, func(k []byte, a, b int) (bool, error) {
		if fold.MemberKeyIs(k, field) {
			if result != nil {
				return false, fold.ErrScanMalformed
			}
			result = obj[a:b]
		}
		return false, nil
	})
	if err != nil {
		return nil
	}
	return result
}
