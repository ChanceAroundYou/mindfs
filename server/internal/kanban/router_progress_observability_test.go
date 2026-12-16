package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

type routerSessionReadPayload struct {
	Blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"blocks"`
	Progress routerSessionProgress `json:"progress"`
}

// fakeToolCallReplay 只服务进度视图：返回这一会话已完成的工具调用。
type fakeToolCallReplay struct {
	calls map[string][]RouterToolCallBlock
	err   error
}

func (f *fakeToolCallReplay) ReadCompletedToolCalls(ctx context.Context, rootID, sessionKey string) ([]RouterToolCallBlock, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.calls[sessionKey], nil
}

// Router 读会话时必须能区分「在跑工具 / 有输出」和「绝对静默」，以及「读取失败」。
// 只有文本块时这三者看起来完全一样。
func TestRouterReadSessionDistinguishesToolProgressFromNoProgress(t *testing.T) {
	store, env, _ := readSessionEnv(t)
	env.toolReplay = &fakeToolCallReplay{}

	read := func(t *testing.T) routerSessionReadPayload {
		t.Helper()
		raw, err := env.readSession(context.Background(), "sess-node", "", 0, 1, 0)
		if err != nil {
			t.Fatalf("readSession: %v", err)
		}
		var payload routerSessionReadPayload
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			t.Fatalf("decode readSession payload: %v", err)
		}
		return payload
	}

	silent := read(t)
	if silent.Progress.ToolCalls != 0 || silent.Progress.HasProgress || silent.Progress.LastOutputAt != "" {
		t.Fatalf("silent progress = %+v, want no tool calls / no output", silent.Progress)
	}

	env.toolReplay = &fakeToolCallReplay{calls: map[string][]RouterToolCallBlock{
		"sess-node": {
			{TurnID: "turn-1", CallID: "call-1", Title: "Edit", Status: "completed", Kind: "edit"},
			{TurnID: "turn-1", CallID: "call-2", Title: "Bash", Status: "completed", Kind: "shell"},
		},
	}}
	stamp := "2026-12-11T03:17:00Z"
	if _, err := store.db.Exec(`UPDATE workflow_node_runs SET last_output_at = ? WHERE session_key = ?`, stamp, "sess-node"); err != nil {
		t.Fatalf("seed last_output_at: %v", err)
	}

	active := read(t)
	if active.Progress.ToolCalls != 2 || !active.Progress.HasProgress || active.Progress.LastOutputAt != stamp {
		t.Fatalf("active progress = %+v, want 2 calls and stamp %q", active.Progress, stamp)
	}

	env.toolReplay = &fakeToolCallReplay{err: errors.New("replay unavailable")}
	broken := read(t)
	if !strings.Contains(broken.Progress.Error, "replay unavailable") {
		t.Fatalf("progress error = %q, want replay failure surfaced instead of looking like no progress", broken.Progress.Error)
	}
	if len(broken.Blocks) == 0 {
		t.Fatal("progress read failure must not drop the transcript blocks")
	}
}
