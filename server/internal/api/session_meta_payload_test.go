package api

import (
	"testing"

	"mindfs/server/internal/session"
)

// session.meta.updated 的会话片段必须带 work_dir。
//
// 曾经这里漏了它，而前端 realtimeWsSessionMeta 早就按 `typeof work_dir === "string"`
// 合并：服务端不发 → 覆盖分支永远不触发 → repoint 换完目录，选中会话的 cwd 停在旧值，
// 只有重开会话才变。这条钉住「有效路径」和「空串也照发」两件事 —— 空串是「回主
// checkout」的合法值，不能因为零值就省略（那样前端拿不到「清空」信号）。
func TestSessionMetaPayloadIncludesWorkDir(t *testing.T) {
	sess := &session.Session{Key: "k", Type: session.TypeChat, WorkDir: "/repo/.worktree/session-0101-01"}
	payload := sessionMetaPayload(sess)
	got, ok := payload["work_dir"]
	if !ok {
		t.Fatal("payload 缺少 work_dir：前端 cwd 将无法实时更新")
	}
	if got != sess.WorkDir {
		t.Fatalf("work_dir = %#v, want %q", got, sess.WorkDir)
	}

	sess.WorkDir = ""
	payload = sessionMetaPayload(sess)
	if got, ok := payload["work_dir"]; !ok || got != "" {
		t.Fatalf("空 work_dir 也应下发空串（清空信号），得到 ok=%v value=%#v", ok, got)
	}
}
