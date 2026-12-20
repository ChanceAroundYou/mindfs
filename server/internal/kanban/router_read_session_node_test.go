package kanban

// router_read_node_session(node_id) 的针对性测试。
//
// 钉住的核心事实：监管块刻意不带会话键，所以 Router 手上没有键可传；缺省路径只给
// 「本任务最近一次节点执行的会话」。三条并行 lane 里这分不出是哪条 —— 「读 unknown
// 那个节点」这条正路走不通。点名 node_id 由服务端解析成该节点最新一次尝试的会话，
// 既保住「不在 payload 里泄漏会话键」，又能指到具体某条。

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestReadSessionTargetsNamedNodeNotTheMostRecent(t *testing.T) {
	f := newRouterEventFixture(t)
	run := f.addRun(t, "task-1", "run-1", "user", map[string]string{"agent-1": "pending", "agent-2": "pending"})
	base := time.Now().UTC()
	// agent-1 先起、agent-2 后起：缺省路径会挑 agent-2，而 Router 想读的是 agent-1。
	insertRunflowNode(t, f.svc, f.store, f.root, RunflowNode{
		ID: "nr-a1", RunID: run.ID, NodeID: "agent-1", Attempt: 1,
		Status: RunflowNodeUnknown, SessionKey: "sess-a1",
		StartedAt: base.Add(-time.Hour),
	})
	insertRunflowNode(t, f.svc, f.store, f.root, RunflowNode{
		ID: "nr-a2", RunID: run.ID, NodeID: "agent-2", Attempt: 1,
		Status: RunflowNodeUnknown, SessionKey: "sess-a2",
		StartedAt: base.Add(-10 * time.Minute),
	})
	reader := &fakeTailReader{blocks: map[string][]RouterTranscriptBlock{
		"sess-a1": {{Type: "text", Text: "agent-1 的产物在 /work/a1"}},
		"sess-a2": {{Type: "text", Text: "agent-2 的产物在 /work/a2"}},
	}}
	rs := newRouterService(f.svc, f.root.ID, f.svc.RouterConfig(), f.store)
	brief, err := rs.turnBrief(context.Background(), "task-1",
		RouterTrigger{Kind: RouterTriggerUserMessage, TaskID: "task-1", RootID: f.root.ID, Mode: RouterModeRoute},
		f.svc.RouterConfig())
	if err != nil {
		t.Fatalf("turnBrief: %v", err)
	}
	env := &routerToolEnv{
		brief:       brief,
		store:       f.store,
		transcripts: reader,
		collector:   newRouterTurnCollector(f.svc.RouterConfig()),
	}
	spec := env.readSessionTool()
	raw, err := json.Marshal(map[string]any{"node_id": "agent-1"})
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	out, err := spec.Handler(context.Background(), raw)
	if err != nil {
		t.Fatalf("router_read_node_session(node_id=agent-1): %v", err)
	}
	if !strings.Contains(out, "agent-1 的产物") {
		t.Fatalf("read the wrong session: %s", out)
	}
	var got struct {
		SessionKey string `json:"session_key"`
		NodeID     string `json:"node_id"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if got.SessionKey != "sess-a1" || got.NodeID != "agent-1" {
		t.Fatalf("payload = %+v, want sess-a1 / agent-1", got)
	}
	if !brief.TranscriptEvidence {
		t.Fatal("reading a named node did not set the transcript evidence flag")
	}
}

func TestReadSessionRejectsNodeWithoutItsOwnSession(t *testing.T) {
	f := newRouterEventFixture(t)
	run := f.addRun(t, "task-1", "run-1", "user", map[string]string{"agent-1": "pending"})
	insertRunflowNode(t, f.svc, f.store, f.root, RunflowNode{
		ID: "nr-q", RunID: run.ID, NodeID: "agent-1", Attempt: 1,
		Status: RunflowNodeQueued, SessionKey: "",
	})
	rs := newRouterService(f.svc, f.root.ID, f.svc.RouterConfig(), f.store)
	brief, err := rs.turnBrief(context.Background(), "task-1",
		RouterTrigger{Kind: RouterTriggerUserMessage, TaskID: "task-1", RootID: f.root.ID, Mode: RouterModeRoute},
		f.svc.RouterConfig())
	if err != nil {
		t.Fatalf("turnBrief: %v", err)
	}
	env := &routerToolEnv{brief: brief, store: f.store, collector: newRouterTurnCollector(f.svc.RouterConfig())}
	raw, _ := json.Marshal(map[string]any{"node_id": "agent-9"})
	if _, err := env.readSessionTool().Handler(context.Background(), raw); err == nil {
		t.Fatal("read_session on a node with no session accepted")
	} else if !strings.Contains(err.Error(), "no session of its own yet") {
		t.Fatalf("unexpected error: %v", err)
	}
}
