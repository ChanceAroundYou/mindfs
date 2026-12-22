package api

import (
	"context"
	"log"
	"strings"

	"github.com/gorilla/websocket"
)

// handleSessionLoginInput 把用户在 login 卡片里粘贴的授权码写回正在等待输入的
// 终端登录进程。载荷只有 login_id 与 input，不依赖会话；授权码不会被记录。
func (h *WSHandler) handleSessionLoginInput(ctx context.Context, conn *websocket.Conn, clientID string, req WSRequest) {
	_ = ctx
	loginID := strings.TrimSpace(getString(req.Payload, "login_id"))
	input := getString(req.Payload, "input")
	if loginID == "" || strings.TrimSpace(input) == "" {
		h.sendWSError(conn, clientID, req.ID, "invalid_request", "login_id and input required")
		return
	}
	pool := h.AppContext.GetAgentPool()
	if pool == nil {
		h.sendWSError(conn, clientID, req.ID, "session.login_input_failed", "agent pool is not configured")
		return
	}
	if err := pool.SubmitLoginInput(loginID, input); err != nil {
		log.Printf("[ws] session.login_input.error login_id=%s err=%v", loginID, err)
		h.sendWSError(conn, clientID, req.ID, "session.login_input_failed", err.Error())
	}
}
