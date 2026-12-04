package kanban

import (
	"encoding/json"
	"strings"
)

// workflow_runs 与其它 workflow 写路径共用的 JSON 编解码小工具。

func marshalWorkflowJSON(v any) (string, error) { b, err := json.Marshal(v); return string(b), err }
func unmarshalWorkflowJSON[T any](s string) (T, error) {
	var v T
	if strings.TrimSpace(s) == "" {
		return v, nil
	}
	return v, json.Unmarshal([]byte(s), &v)
}
