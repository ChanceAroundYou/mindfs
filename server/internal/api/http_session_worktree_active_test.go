package api

import (
	"os"
	"path/filepath"
	"testing"

	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/session"
)

// worktree_active 是标题栏小圆点与侧栏绿色 worktree 标签共用的唯一判据，必须同时穿过
// 列表、详情、WS meta 三处白名单。2026-11-30 实测：multi_root 列表有该字段，但
// GET /api/sessions/{key} 没有，选中会话的缓存快照因此丢失 true，标题栏圆点永远不亮，
// 而侧栏仍亮 —— 两处读的字段名相同，差别只在 payload 是否带这格。
func TestSessionPayloadsCarryWorktreeActive(t *testing.T) {
	dir := t.TempDir()
	// linked worktree 的判据是 .git 为普通文件（主 checkout 的 .git 是目录）。
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: /tmp/main/.git/worktrees/wt\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sess := &session.Session{
		Key:  "k1",
		Type: session.TypeChat,
		Name: "Chat",
		RelatedWorktree: &session.RelatedWorktree{
			RootID: "mindfs",
			Path:   dir,
			Branch: "worktree-test",
		},
	}

	if got := sessionListResponse(sess, "")["worktree_active"]; got != true {
		t.Fatalf("list payload worktree_active = %#v, want true", got)
	}

	h := &HTTPHandler{}
	detail := h.sessionResponse(sess, agenttypes.ContextWindow{}, nil, nil, nil)
	if got := detail["worktree_active"]; got != true {
		t.Fatalf("detail payload worktree_active = %#v, want true", got)
	}

	if got := sessionMetaUpdatedPayload(sess)["worktree_active"]; got != true {
		t.Fatalf("session.meta.updated worktree_active = %#v, want true", got)
	}
}
