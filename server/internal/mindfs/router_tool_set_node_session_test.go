package mindfs

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// set_node_session 是「绑定改档 + 搬目录」二合一的工具（目标工具面 24.3 把
// repoint_node_session 并进这里）。分支判据是 target_path 字段是否给出：
// 给了就搬目录（session_key 必填，target_path 可空 = 项目主 checkout），
// 没给就改绑定（node_id + session_key）。两个模式互斥，混给直接被拒。

type stubSessionRepointer struct{}

func (s *stubSessionRepointer) RepointSessionForRouter(context.Context, SessionRepointInput) error {
	return nil
}

func repointToolEnv(repointer ActivitySessionRepointer, rootID string) *routerToolEnv {
	return &routerToolEnv{
		sessionRepointer: repointer,
		brief:            &SituationBrief{Task: RouterBriefTask{RootID: rootID}},
		collector:        newRouterTurnCollector(RouterConfig{}.Normalized()),
	}
}

// 搬目录分支：给了 target_path 就记 RepointSession；target_path 空串 = 主 checkout。
func TestRouterSetNodeSessionRepointsWithTargetPath(t *testing.T) {
	ctx := context.Background()
	env := repointToolEnv(&stubSessionRepointer{}, "root-1")
	tool := toolByName(t, env, "router_set_node_session")

	out, err := tool.Handler(ctx, json.RawMessage(`{"session_key":"sess-2","target_path":"/work/target"}`))
	if err != nil {
		t.Fatalf("repoint with target_path: %v", err)
	}
	if !strings.Contains(out, string(RouterActionRepointSession)) {
		t.Fatalf("output %q, want repoint_session recorded", out)
	}
	actions := calledActions(t, env)
	if len(actions) != 1 || actions[0].Kind != RouterActionRepointSession {
		t.Fatalf("actions = %+v, want one repoint_session", actions)
	}
	if actions[0].SessionKey != "sess-2" || actions[0].TargetPath != "/work/target" {
		t.Fatalf("action = %+v, want sess-2 → /work/target", actions[0])
	}
	if err := validateRouterActions(env.brief, actions, RouterConfig{}.Normalized()); err != nil {
		t.Fatalf("validate: %v", err)
	}
}

// target_path 空串也是「给了」：搬回项目主 checkout 要显式选择，防止把
// 「只给 session_key」的绑定调用误判成搬目录。
func TestRouterSetNodeSessionRepointsToMainCheckout(t *testing.T) {
	env := repointToolEnv(&stubSessionRepointer{}, "root-1")
	tool := toolByName(t, env, "router_set_node_session")
	if _, err := tool.Handler(context.Background(), json.RawMessage(`{"session_key":"sess-2","target_path":""}`)); err != nil {
		t.Fatalf("repoint to main checkout: %v", err)
	}
	actions := calledActions(t, env)
	if len(actions) != 1 || actions[0].Kind != RouterActionRepointSession || actions[0].TargetPath != "" {
		t.Fatalf("actions = %+v, want repoint_session with empty target", actions)
	}
}

// 缺 session_key 两条分支都过不去；node_id 与 target_path 互斥。
func TestRouterSetNodeSessionRejectsMixedAndMissingArgs(t *testing.T) {
	env := repointToolEnv(&stubSessionRepointer{}, "root-1")
	tool := toolByName(t, env, "router_set_node_session")

	if _, err := tool.Handler(context.Background(), json.RawMessage(`{"node_id":"n-1"}`)); err == nil || !strings.Contains(err.Error(), "session_key required") {
		t.Fatalf("session_key required: got %v", err)
	}
	if _, err := tool.Handler(context.Background(), json.RawMessage(`{"node_id":"n-1","session_key":"sess-2","target_path":"/work"}`)); err == nil || !strings.Contains(err.Error(), "不能同时给") {
		t.Fatalf("node_id+target_path refusal: got %v", err)
	}
	// 只给 session_key（没给 target_path）：进绑定分支，缺 node_id 如实拒绝，
	// 不会被误当成搬回主 checkout。
	if _, err := tool.Handler(context.Background(), json.RawMessage(`{"session_key":"sess-2"}`)); err == nil || !strings.Contains(err.Error(), "node_id required") {
		t.Fatalf("binding without node_id: got %v", err)
	}
	if got := len(env.collector.snapshot()); got != 0 {
		t.Fatalf("recorded %d actions on refused calls", got)
	}
}

// 端口未配置 / root 为空：搬目录分支的既有前置在合并后仍然成立。
func TestRouterSetNodeSessionRepointPreconditions(t *testing.T) {
	ctx := context.Background()
	noPort := repointToolEnv(nil, "root-1")
	if _, err := toolByName(t, noPort, "router_set_node_session").Handler(ctx, json.RawMessage(`{"session_key":"sess-2","target_path":"/work"}`)); err == nil || !strings.Contains(err.Error(), "端口未配置") {
		t.Fatalf("port unset refusal: got %v", err)
	}
	noRoot := repointToolEnv(&stubSessionRepointer{}, "")
	if _, err := toolByName(t, noRoot, "router_set_node_session").Handler(ctx, json.RawMessage(`{"session_key":"sess-2","target_path":"/work"}`)); err == nil || !strings.Contains(err.Error(), "root 为空") {
		t.Fatalf("root unset refusal: got %v", err)
	}
}

// 绑定分支：把任务关联集里的会话绑到 recovery-required 节点，动作与校验都走老通路。
func TestRouterSetNodeSessionToolBindsExistingSession(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "task-sess-tool", "run-sess-tool", twoAgentGraph())
	_ = startWorkflowAgentNode(t, store, run.ID, "plan", "sess-live")
	nr := startWorkflowAgentNode(t, store, run.ID, "execute", "sess-dead")
	if _, err := store.MarkRunflowNodeRecoveryPending(ctx, nr, "上游 502"); err != nil {
		t.Fatalf("MarkRunflowNodeRecoveryPending: %v", err)
	}
	env := nodeAdminToolEnv(t, store, run.TaskID)
	tool := toolByName(t, env, "router_set_node_session")
	if _, err := tool.Handler(ctx, json.RawMessage(`{"node_id":"execute","session_key":"sess-live","reason":"对齐活会话"}`)); err != nil {
		t.Fatalf("bind: %v", err)
	}
	actions := calledActions(t, env)
	if len(actions) != 1 || actions[0].Kind != RouterActionSetNodeSession {
		t.Fatalf("actions = %+v, want one set_node_session", actions)
	}
	if actions[0].NodeID != "execute" || actions[0].BoundSessionKey != "sess-live" {
		t.Fatalf("action = %+v, want execute → sess-live", actions[0])
	}
	if err := validateRouterActions(env.brief, actions, RouterConfig{}.Normalized()); err != nil {
		t.Fatalf("validate: %v", err)
	}
}

func TestValidateRouterActionsRepoint(t *testing.T) {
	err := validateRouterActions(nil, []RouterAction{{Kind: RouterActionRepointSession}}, RouterConfig{}.Normalized())
	if err == nil || !strings.Contains(err.Error(), "session_key") {
		t.Fatalf("repoint without session_key: got %v", err)
	}
}
