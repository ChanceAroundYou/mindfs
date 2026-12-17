package kanban

import (
	"fmt"
	"strings"
)

// SessionBinding 定义一个可运行 Agent 节点的会话来源。每个可运行节点恰好绑定
// 一个会话；不同节点可以绑定同一会话（共享会话由投递串行机制排序）。
type SessionBinding struct {
	Mode      string `json:"mode"`
	SessionID string `json:"session_id,omitempty"`
}

const (
	SessionBindingNew         = "new"
	SessionBindingSessionID   = "session_id"
	SessionBindingRunflowMain = "runflow_main"
)

// ParseSessionBinding 解析节点参数 session_binding。缺省为「未指定」（Mode 为空），
// 沿用 session_reuse_policy。session_id 模式必须携带非空 ID：绑定缺失不是静默
// 新建的理由，显式拒绝比悄悄换会话更诚实。
func ParseSessionBinding(node WorkflowNode) (SessionBinding, error) {
	raw, ok := node.Params["session_binding"]
	if !ok || raw == nil {
		return SessionBinding{}, nil
	}
	switch v := raw.(type) {
	case string:
		mode := strings.TrimSpace(v)
		if mode == "" {
			return SessionBinding{}, nil
		}
		switch mode {
		case SessionBindingNew, SessionBindingRunflowMain:
			return SessionBinding{Mode: mode}, nil
		case SessionBindingSessionID:
			return SessionBinding{}, fmt.Errorf("session_binding %s requires session_id", SessionBindingSessionID)
		default:
			return SessionBinding{}, fmt.Errorf("unknown session_binding mode: %s", mode)
		}
	case map[string]any:
		mode := strings.TrimSpace(stringOfAny(v["mode"]))
		id := strings.TrimSpace(stringOfAny(v["session_id"]))
		switch mode {
		case SessionBindingNew, SessionBindingRunflowMain:
			return SessionBinding{Mode: mode}, nil
		case SessionBindingSessionID:
			if id == "" {
				return SessionBinding{}, fmt.Errorf("session_binding %s requires session_id", SessionBindingSessionID)
			}
			return SessionBinding{Mode: mode, SessionID: id}, nil
		case "":
			return SessionBinding{}, fmt.Errorf("session_binding requires mode")
		default:
			return SessionBinding{}, fmt.Errorf("unknown session_binding mode: %s", mode)
		}
	default:
		return SessionBinding{}, fmt.Errorf("session_binding must be a string or object")
	}
}

func stringOfAny(v any) string {
	s, _ := v.(string)
	return s
}
