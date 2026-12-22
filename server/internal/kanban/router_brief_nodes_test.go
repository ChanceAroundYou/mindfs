package kanban

import (
	"context"
	"strings"
	"testing"
)

// W2 T1：brief 里的逐节点卡片。Router 要当节点级管理员，就得在**一次决策**里
// 看见每个节点现在是什么状态、跑过几次、上一次说了什么、现在能对它做什么 ——
// 而不是每问一个节点调一次工具。动作表由状态唯一决定，模型不猜。

func TestBriefRunCarriesNodeCards(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "task-cards", "run-cards", WorkflowDefinition{
		Nodes: []WorkflowNode{
			{ID: "execute", Kind: NodeKindAgent, Params: map[string]any{"prompt": "改代码"}},
			{ID: "verify", Kind: NodeKindAgent, Params: map[string]any{"prompt": "验证"}},
		},
		Edges: []WorkflowEdge{{From: "execute", To: "verify"}},
	})
	nr := startWorkflowAgentNode(t, store, run.ID, "execute", "sess-execute")
	if _, err := store.MarkRunflowNodeRecoveryPending(ctx, nr, "上游 502，回合未完成"); err != nil {
		t.Fatalf("MarkRunflowNodeRecoveryPending: %v", err)
	}
	task, err := store.GetTask(ctx, "task-cards")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	brief, err := buildSituationBrief(ctx, store, nil, RouterConfig{}.Normalized(), task, RouterTriggerUserMessage, "")
	if err != nil {
		t.Fatalf("buildSituationBrief: %v", err)
	}
	if brief.LatestRun == nil || len(brief.LatestRun.Nodes) != 2 {
		t.Fatalf("node cards = %+v, want two cards", brief.LatestRun)
	}
	failed, pending := brief.LatestRun.Nodes[0], brief.LatestRun.Nodes[1]
	if failed.NodeID != "execute" || failed.Kind != NodeKindAgent || failed.Status != RunflowNodePending {
		t.Fatalf("failed card = %+v", failed)
	}
	if !strings.Contains(failed.Summary, "502") {
		t.Fatalf("failed card summary = %q, want the last output excerpt", failed.Summary)
	}
	if !hasBriefNodeAction(failed, "resume_node") || !hasBriefNodeAction(failed, "update_node") {
		t.Fatalf("failed card actions = %v, want resume_node + update_node", failed.Actions)
	}
	if pending.NodeID != "verify" || pending.Status != RunflowNodePending {
		t.Fatalf("pending card = %+v", pending)
	}
	if !hasBriefNodeAction(pending, "cancel_node") || !hasBriefNodeAction(pending, "update_node") {
		t.Fatalf("pending card actions = %v, want cancel_node + update_node", pending.Actions)
	}
	if !hasBriefNodeAction(pending, "resume_node") || hasBriefNodeAction(pending, "retry_node") {
		t.Fatalf("pending card must offer resume, not retry: %v", pending.Actions)
	}
}

// 运行中的节点可以停、插话，也可以按计划修改未完成节点的模型/会话配置；
// 状态流转仍由 pending_reason 等约束守住。
func TestBriefNodeCardRunningOffersStopAndSpeak(t *testing.T) {
	ctx := context.Background()
	store, _, run, _ := newWorkflowCommentFixture(t, "task-cards-run", "run-cards-run", WorkflowDefinition{
		Nodes: []WorkflowNode{{ID: "execute", Kind: NodeKindAgent, Params: map[string]any{"prompt": "改代码"}}},
	})
	startWorkflowAgentNode(t, store, run.ID, "execute", "sess-execute")
	task, err := store.GetTask(ctx, "task-cards-run")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	brief, err := buildSituationBrief(ctx, store, nil, RouterConfig{}.Normalized(), task, RouterTriggerUserMessage, "")
	if err != nil {
		t.Fatalf("buildSituationBrief: %v", err)
	}
	card := brief.LatestRun.Nodes[0]
	if card.Status != RunflowNodeRunning {
		t.Fatalf("card status = %q, want running (projection may lag the row)", card.Status)
	}
	// 在跑的 Agent 节点有三档处置：收掉（cancel）、只停这一回合（interrupt）、
	// 把 Router 自己的话送进去（send）。只留 cancel 等于「想停一条跑偏的 lane
	// 就只能判死它」。
	want := []string{"cancel_node", "interrupt_node", "send_to_node", "update_node", "set_node_session"}
	if len(card.Actions) != len(want) {
		t.Fatalf("running card actions = %v, want %v", card.Actions, want)
	}
	for i, w := range want {
		if card.Actions[i] != w {
			t.Fatalf("running card actions = %v, want %v", card.Actions, want)
		}
	}
}

// 卡片有上限：节点很多的图不能把 brief 撑爆，超出的节点只保留总数。
func TestBriefNodeCardsAreCapped(t *testing.T) {
	ctx := context.Background()
	nodes := make([]WorkflowNode, 0, 24)
	for i := 0; i < 24; i++ {
		nodes = append(nodes, WorkflowNode{ID: "n" + string(rune('a'+i)), Kind: NodeKindAgent, Params: map[string]any{"prompt": "x"}})
	}
	store, _, run, _ := newWorkflowCommentFixture(t, "task-cards-cap", "run-cards-cap", WorkflowDefinition{Nodes: nodes})
	task, err := store.GetTask(ctx, "task-cards-cap")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if run == nil {
		t.Fatal("run missing")
	}
	brief, err := buildSituationBrief(ctx, store, nil, RouterConfig{}.Normalized(), task, RouterTriggerUserMessage, "")
	if err != nil {
		t.Fatalf("buildSituationBrief: %v", err)
	}
	if got := len(brief.LatestRun.Nodes); got != briefNodeCardLimit {
		t.Fatalf("cards = %d, want the cap %d", got, briefNodeCardLimit)
	}
	if brief.LatestRun.NodeCardsTruncated != len(nodes)-briefNodeCardLimit {
		t.Fatalf("truncated = %d, want %d", brief.LatestRun.NodeCardsTruncated, len(nodes)-briefNodeCardLimit)
	}
}

func hasBriefNodeAction(card RouterBriefNode, action string) bool {
	for _, got := range card.Actions {
		if got == action {
			return true
		}
	}
	return false
}

// 卡片也要参与 brief 的 24 KiB 硬上限裁剪：16 张卡片各带 240 字节摘要时会和
// 其它段抢预算，超限必须先压卡片（摘要在前、条数在后），并把省略数写进
// node_cards_truncated —— 悄悄少几张卡比报错更糟。
func TestCapSituationBriefTrimsNodeCards(t *testing.T) {
	cards := make([]RouterBriefNode, 0, briefNodeCardLimit)
	for i := 0; i < briefNodeCardLimit; i++ {
		cards = append(cards, RouterBriefNode{
			NodeID:  "n" + string(rune('a'+i)),
			Kind:    NodeKindAgent,
			Status:  RunflowNodeFail,
			Summary: strings.Repeat("x", routerBriefNodeExcerpt),
		})
	}
	brief := &SituationBrief{
		Version: routerBriefVersion,
		Trigger: RouterBriefTrigger{Kind: RouterTriggerUserMessage},
		LatestRun: &RouterBriefRun{
			ID:     "run-cap",
			Status: StatusRunning,
			Nodes:  cards,
		},
	}
	// 塞一段超长留言把 brief 顶过上限，让裁剪只可能发生在卡片上。
	brief.Trigger.UserMessage = &RouterBriefUserMessage{Body: strings.Repeat("y", routerBriefMaxBytes)}
	capped := capSituationBrief(brief)
	if size := briefSize(capped); size > routerBriefMaxBytes {
		t.Fatalf("capped brief = %d bytes, want <= %d", size, routerBriefMaxBytes)
	}
	if capped.LatestRun == nil || len(capped.LatestRun.Nodes) == 0 {
		t.Fatalf("node cards dropped entirely: %+v", capped.LatestRun)
	}
	for _, card := range capped.LatestRun.Nodes {
		if len(card.Summary) > routerBriefNodeExcerpt/2+3 {
			t.Fatalf("card summary = %d bytes, want the shortened tier", len(card.Summary))
		}
	}
}

// 卡片要带「这个节点现在用的什么模型档」：Router 要决定改不改档，先得看见现值 ——
// 否则只能盲改，或者在用户问「为什么慢」时答不上来。未设模型档的节点留空。
func TestBriefNodeCardCarriesModel(t *testing.T) {
	ctx := context.Background()
	store, _, _, _ := newWorkflowCommentFixture(t, "task-cards-model", "run-cards-model", WorkflowDefinition{
		Nodes: []WorkflowNode{
			{ID: "execute", Kind: NodeKindAgent, Params: map[string]any{"prompt": "改代码", "model": "sonnet"}},
			{ID: "verify", Kind: NodeKindAgent, Params: map[string]any{"prompt": "验证"}},
		},
		Edges: []WorkflowEdge{{From: "execute", To: "verify"}},
	})
	task, err := store.GetTask(ctx, "task-cards-model")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	brief, err := buildSituationBrief(ctx, store, nil, RouterConfig{}.Normalized(), task, RouterTriggerUserMessage, "")
	if err != nil {
		t.Fatalf("buildSituationBrief: %v", err)
	}
	if brief.LatestRun == nil || len(brief.LatestRun.Nodes) != 2 {
		t.Fatalf("node cards = %+v", brief.LatestRun)
	}
	if got := brief.LatestRun.Nodes[0].Model; got != "sonnet" {
		t.Fatalf("execute card model = %q, want sonnet", got)
	}
	if got := brief.LatestRun.Nodes[1].Model; got != "" {
		t.Fatalf("verify card model = %q, want empty (no override)", got)
	}
}
