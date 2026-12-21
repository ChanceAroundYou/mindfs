package kanban

// Situation Brief 的各个视图：活动、任务状态、Run 与节点卡片、活动执行、可用
// workflow，以及最后的截断工具。类型与入口在 router_brief.go。
// 从该文件拆出（硬线 500，2026-11-22）。

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"
)

// mergeRecentActivities 把 router_decisions 持久化的用户留言投影与旧活动行按
// 时间合并（新运行时的对话背景不再依赖活动表），ID 去重后只保留最近
// routerBriefMaxActivities 条。旧库任务没有决策载荷，原样保留旧行。
func mergeRecentActivities(legacy []RouterBriefActivity, messages []routerUserMessageRecord) []RouterBriefActivity {
	type timedActivity struct {
		at   time.Time
		item RouterBriefActivity
	}
	seen := make(map[string]bool, len(legacy)+len(messages))
	var all []timedActivity
	for _, item := range legacy {
		if item.ID == "" || seen[item.ID] {
			continue
		}
		seen[item.ID] = true
		all = append(all, timedActivity{parseRouterTime(item.At), item})
	}
	for _, message := range messages {
		if message.ID == "" || seen[message.ID] {
			continue
		}
		seen[message.ID] = true
		all = append(all, timedActivity{message.At, RouterBriefActivity{
			ID:          message.ID,
			Type:        ActivityTypeUserComment,
			Role:        RoleUser,
			BodyExcerpt: truncateRouterRunes(message.Body, routerBriefActivityExcerptRunes),
			At:          message.At.UTC().Format(rfc3339),
		}})
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].at.Before(all[j].at) })
	start := len(all) - routerBriefMaxActivities
	if start < 0 {
		start = 0
	}
	out := make([]RouterBriefActivity, 0, len(all)-start)
	for _, item := range all[start:] {
		out = append(out, item.item)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// briefPendingQuestion 从本任务的活动列表里找最早一张仍开着的 Router
// 提问卡（session_key 为空、status=waiting_user）。顺序与正文来自调用方
// 同一次 List，零额外查库；解析失败的卡跳过不猜。
func briefPendingQuestion(items []*TaskActivity) *RouterBriefPendingQuestion {
	for _, item := range items {
		if item == nil || item.Type != ActivityTypeQuestion ||
			item.Status != ActivityStatusWaitingUser || strings.TrimSpace(item.SessionKey) != "" {
			continue
		}
		var payload routerQuestionPayload
		if err := json.Unmarshal([]byte(item.PayloadJSON), &payload); err != nil || len(payload.Questions) == 0 {
			continue
		}
		question := strings.TrimSpace(payload.Questions[0].Question)
		if question == "" {
			question = strings.TrimSpace(item.Body)
		}
		out := &RouterBriefPendingQuestion{ActivityID: item.ID, Question: question}
		labels := pendingQuestionOptions(item.PayloadJSON)
		if len(labels) > 0 {
			out.Options = map[string][]string{"q_0": labels}
		}
		return out
	}
	return nil
}

// pendingQuestionOptions 从一张提问卡载荷里摘第一题的选项标签；载荷里
// 没有 options 数组（自由文本提问）时返回 nil。
func pendingQuestionOptions(payloadJSON string) []string {
	var raw struct {
		Questions []struct {
			Options []struct {
				Label string `json:"label"`
			} `json:"options"`
		} `json:"questions"`
	}
	if err := json.Unmarshal([]byte(payloadJSON), &raw); err != nil || len(raw.Questions) == 0 {
		return nil
	}
	out := make([]string, 0, len(raw.Questions[0].Options))
	for _, opt := range raw.Questions[0].Options {
		if label := strings.TrimSpace(opt.Label); label != "" {
			out = append(out, label)
		}
	}
	return out
}

func briefActivities(items []*TaskActivity, triggerUserActivityID string) []RouterBriefActivity {
	if len(items) == 0 {
		return nil
	}
	start := len(items) - routerBriefMaxActivities
	if start < 0 {
		start = 0
	}
	out := make([]RouterBriefActivity, 0, len(items)-start)
	for _, item := range items[start:] {
		if item == nil {
			continue
		}
		out = append(out, RouterBriefActivity{
			ID:          item.ID,
			Type:        item.Type,
			Role:        item.Role,
			Purpose:     item.Purpose,
			Status:      item.Status,
			BodyExcerpt: truncateRouterRunes(item.Body, routerBriefActivityExcerptRunes),
			At:          item.CreatedAt.UTC().Format(rfc3339),
		})
	}
	return out
}

// briefTaskStatus 是 brief 里「任务现在到底在干什么」的唯一来源。
//
// 任务行的 status 由另一条投影写入，可能落后于 Run 的节点事实（实测：任务行
// 落后、节点却在 running）。brief 是 Router 的唯一世界快照，陈旧状态会直接
// 变成错误决策，所以这里以 Run 投影为准；任务已经终态时采信任务行（投影不该
// 覆盖操作员结论）。paused/waiting_user 已退休（§3.1），旧库读到也归一为
// pending/cancelled（PublicState）。
func briefTaskStatus(run *Runflow, task Task) string {
	if isTerminalStatus(task.Status) {
		return task.Status
	}
	if run == nil {
		return task.Status
	}
	derived := taskStatusFromRun(run)
	// 投影是节点事实，但两份证据都可能落后：任务行会停在上一轮的 waiting_user，
	// 而 NodeStates 在节点刚 claim 的那一瞬间也可能还没写进去（RunflowNode 行已经是
	// running）。两边都说「有活动」时以投影为准；一边说在跑、另一边说空闲时采信
	// 更活跃的那个——宁可多报一次活动，也不要把一条本该转交的留言判成新开一轮。
	//
	// 但终态的 Run 只有在任务行也是终态时才算任务结论。任务行不是终态，说明这
	// 条 Run 只是上一轮的证据（被取代、或用户点了「回到待审核」）：采信任务行，
	// 否则 apply 闸门会拿旧结论把新留言判成「任务已结束」。
	if isTerminalStatus(derived) {
		return task.Status
	}
	if isActiveTaskStatus(derived) {
		return derived
	}
	if isActiveTaskStatus(task.Status) {
		return task.Status
	}
	if derived != "" {
		return derived
	}
	return task.Status
}

// briefRun 汇总 Run 的节点状态。runflowNodes 是调用方一次取出的行（可传 nil，只
// 看投影）。
//
// 投影只在节点终态时写，所以「空投影 + unknown 行」（#86）必须由行补上：否则
// 摘要永远是 0 个节点，Router 看不到这一轮到底做过什么。
func briefRun(ctx context.Context, store *TaskStore, run *Runflow, task Task, runflowNodes []RunflowNode) *RouterBriefRun {
	if run == nil {
		return nil
	}
	summary := map[string]int{"total": 0, "success": 0, "running": 0, "pending": 0, "failed": 0, "waiting_user": 0, "cancelled": 0, "unknown": 0}
	if runflowNodes == nil && store != nil {
		runflowNodes, _ = store.ListRunflowNodes(ctx, run.ID)
	}
	latest := latestRunflowNodeStatus(runflowNodes)
	reasons := latestRunflowNodePendingReasons(runflowNodes)
	for nodeID, status := range latest {
		briefCountSummary(summary, status, reasons[nodeID])
	}
	for nodeID, status := range run.NodeStates {
		if _, ok := latest[nodeID]; ok {
			continue
		}
		// 只有投影、没有行的节点（notify 一类）拿不到诊断原因，按状态计桶。
		briefCountSummary(summary, status, "")
	}
	// waiting / failed 必须按**每个节点的最新一次尝试**算。按全部历史行收集会
	// 把「上一轮停在等待、这一轮已失败」的节点同时报成等待中（#155 03:15:08Z）。
	// 有效的状态与卡片同一口径：行优先、投影兜底；「等待」按 pending 行的诊断
	// 原因识别（waiting_user 状态已退休）。
	effective := make(map[string]string, len(run.Graph.Nodes))
	waiting := make([]string, 0)
	failed := make([]string, 0)
	for _, node := range run.Graph.Nodes {
		status := effectiveNodeStatus(node.ID, run.NodeStates, latest[node.ID])
		effective[node.ID] = status
		if status == RunflowNodePending && workflowNodeAwaitingUser(reasons[node.ID]) {
			waiting = append(waiting, node.ID)
		} else if status == RunflowNodeFail {
			failed = append(failed, node.ID)
		}
	}
	projected := *run
	projected.NodeStates = effective
	cards, truncated := briefNodeCards(run, runflowNodes)
	return &RouterBriefRun{
		ID:                 run.ID,
		Graph:              run.Graph,
		Revision:           run.Revision,
		Outcome:            ProjectStatusFromRun(&projected),
		Status:             briefTaskStatus(run, task),
		Version:            run.Version,
		NodeSummary:        summary,
		WaitingUserNodes:   waiting,
		FailedNodes:        failed,
		Nodes:              cards,
		NodeCardsTruncated: truncated,
	}
}

// routerBriefActionRun returns the single Run a Router action may target in
// this turn. User-message turns use the task's current Run; supervision events
// use only the Run bound to that event, never whatever happens to be latest.
func routerBriefActionRun(brief *SituationBrief) *RouterBriefRun {
	if brief == nil {
		return nil
	}
	if brief.Event != nil {
		return brief.EventRun
	}
	return brief.LatestRun
}

// graphNodeModel 读节点当前的模型档（params.model）。空 = 跟随 harness 默认，
// 卡片留空而不是编一个名字：Router 只能报告它真的知道的东西。
func graphNodeModel(node WorkflowNode) string {
	if node.Params == nil {
		return ""
	}
	model, _ := node.Params["model"].(string)
	return strings.TrimSpace(model)
}

// briefNodeCards 按图顺序给每个顶层节点出一张卡。行优先、投影兜底（投影会
// 落后一行，见 effectiveNodeStatus）；动作表由状态唯一决定 —— 运行中只能取消，
// 改档与跳过只在节点不在跑时出现（用户裁定「运行中不切换」）。
func briefNodeCards(run *Runflow, runflowNodes []RunflowNode) ([]RouterBriefNode, int) {
	if run == nil {
		return nil, 0
	}
	type latest struct {
		status        string
		pendingReason string
		summary       string
		session       bool
		// unverified 标「结论是结果转换器兜底出来的」：节点是 success，但机器没
		// 核对过实际产出，完成契约在这一项上不成立（见 evaluateNodeDone）。
		unverified bool
	}
	rows := make(map[string]latest, len(runflowNodes))
	for _, runflowNode := range runflowNodes {
		// Loop 内部行按 (loop_path, iteration) 落自己的事实，不属于顶层节点卡片
		// （与 repairCancelledNodeProjections、CommitWorkflowNodeTransition 同一规则）。
		if runflowNode.LoopPath != "" {
			continue
		}
		// 唯一 Node 模型：顶层节点至多一行，首个命中即权威。
		if _, ok := rows[runflowNode.NodeID]; ok {
			continue
		}
		summary := runflowNodeText(runflowNode, "summary", "reason", "error")
		unverified, _ := runflowNode.Output["unverified"].(bool)
		rows[runflowNode.NodeID] = latest{
			status: runflowNode.Status, pendingReason: runflowNode.PendingReason,
			summary: summary,
			session:    strings.TrimSpace(runflowNode.SessionKey) != "",
			unverified: unverified,
		}
	}
	cards := make([]RouterBriefNode, 0, len(run.Graph.Nodes))
	truncated := 0
	for _, node := range run.Graph.Nodes {
		row := rows[node.ID]
		status := effectiveNodeStatus(node.ID, run.NodeStates, row.status)
		if len(cards) >= briefNodeCardLimit {
			truncated++
			continue
		}
		cards = append(cards, RouterBriefNode{
			NodeID: node.ID,
			Kind:   node.Kind,
			Name:   node.Name,
			Status: status,
			// 只有 agent 节点靠会话接收回复；notify 等节点没有会话是正常的，
			// 卡片不为它们编一个 session_present。
			SessionPresent: node.Kind == NodeKindAgent && row.session,
			Model:          graphNodeModel(node),
			Summary:        truncateRouterText(row.summary, routerBriefNodeExcerpt),
			PendingReason:  row.pendingReason,
			Actions:        briefNodeActions(node, status, row.pendingReason, row.unverified),
		})
	}
	if len(cards) == 0 {
		return nil, truncated
	}
	return cards, truncated
}

// briefRunBucket 把节点状态映射到 node_summary 的桶；未知状态返回空串，
// 宁可少报一个桶也不要把状态名拼进 map 里造出没人认识的新桶。
//
// pending 行按诊断原因分桶：等用户答复/审批的进 waiting_user、待核实的进
// unknown——这两个桶是诊断聚合，不是状态；节点本身只有 6 个状态（§3.4）。
func briefRunBucket(status, pendingReason string) string {
	switch status {
	case RunflowNodeSuccess:
		return "success"
	case RunflowNodeRunning:
		return "running"
	case RunflowNodePending:
		switch pendingReason {
		case RunflowNodePendingReasonAwaitingApproval, RunflowNodePendingReasonAwaitingAnswer, RunflowNodePendingReasonAwaitingUser:
			return "waiting_user"
		case RunflowNodePendingReasonRecoveryRequired:
			return "unknown"
		default:
			return "pending"
		}
	case RunflowNodeFail:
		return "failed"
	case RunflowNodeCancelled:
		return "cancelled"
	default:
		return ""
	}
}

// latestRunflowNodePendingReasons 取每个节点最新一次尝试的诊断原因（与
// latestRunflowNodeStatus 同一「后行覆盖前行」口径）。
func latestRunflowNodePendingReasons(runflowNodes []RunflowNode) map[string]string {
	out := make(map[string]string, len(runflowNodes))
	for _, row := range runflowNodes {
		out[row.NodeID] = row.PendingReason
	}
	return out
}

// briefDelivery 把「留言现在能投给谁」算成一个结论。Router 不需要自己把
// waiting_user_nodes / active_execution / failed_nodes 拼起来判断；三处各读
// 一份事实正是 #155/#158 里回答与执行互相打架的来源。
//
// 优先级：停住等答复且能答复的节点 > 在跑的节点 > 已失败可重试 > 无目标。
func briefDelivery(brief *SituationBrief) *RouterBriefDelivery {
	if brief == nil || brief.LatestRun == nil {
		return &RouterBriefDelivery{Recommended: "none"}
	}
	answerable := make([]string, 0, len(brief.LatestRun.WaitingUserNodes))
	for _, card := range brief.LatestRun.Nodes {
		// HumanGate 只能由人批准/驳回，Router 代答是越权；只有等答复
		// （awaiting_answer）的 pending 行才收留言。
		if card.Status == RunflowNodePending && card.PendingReason == RunflowNodePendingReasonAwaitingAnswer &&
			card.Kind != NodeKindHumanGate && card.SessionPresent {
			answerable = append(answerable, card.NodeID)
		}
	}
	if len(answerable) > 0 {
		return &RouterBriefDelivery{Recommended: "answer", Nodes: answerable}
	}
	if active := brief.ActiveExecution; active != nil && len(active.CurrentNodes) > 0 {
		withSession := make([]string, 0, len(active.CurrentNodes))
		for _, node := range active.CurrentNodes {
			if node.SessionPresent {
				withSession = append(withSession, node.NodeID)
			}
		}
		switch {
		case len(active.CurrentNodes) == 1 && len(withSession) == 1:
			return &RouterBriefDelivery{Recommended: "deliver", Nodes: withSession}
		case len(withSession) == 0:
			return &RouterBriefDelivery{Recommended: "wait", Reason: "节点在跑但还没有会话，留言暂时投不出去"}
		default:
			return &RouterBriefDelivery{Recommended: "wait", Reason: "有多个节点在跑，无法确定投递目标"}
		}
	}
	if len(brief.LatestRun.WaitingUserNodes) > 0 {
		return &RouterBriefDelivery{Recommended: "wait", Reason: "节点停在等待用户，但还没有会话可以答复"}
	}
	if len(brief.LatestRun.FailedNodes) > 0 {
		return &RouterBriefDelivery{Recommended: "retry", Nodes: brief.LatestRun.FailedNodes}
	}
	return &RouterBriefDelivery{Recommended: "none"}
}

// latestRunflowNodeStatus 取每个节点唯一行的状态。行是执行事实，读取侧优先
// 于投影（见 effectiveNodeStatus）；投影只用来补还没有行的节点。
func latestRunflowNodeStatus(runflowNodes []RunflowNode) map[string]string {
	out := make(map[string]string, len(runflowNodes))
	for _, runflowNode := range runflowNodes {
		if runflowNode.LoopPath != "" {
			continue
		}
		if _, ok := out[runflowNode.NodeID]; ok {
			continue
		}
		out[runflowNode.NodeID] = runflowNode.Status
	}
	return out
}

func briefActiveExecution(ctx context.Context, store *TaskStore, run *Runflow, task Task) *RouterBriefExecution {
	execution := &RouterBriefExecution{
		Kind:      "workflow",
		RunID:     run.ID,
		Status:    briefTaskStatus(run, task),
		StartedAt: run.CreatedAt.UTC().Format(rfc3339),
	}
	if store == nil {
		return execution
	}
	runs, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		return execution
	}
	kinds := workflowNodeKinds(run)
	for _, runflowNode := range runs {
		if kinds[runflowNode.NodeID] != NodeKindAgent || runflowNode.Status != RunflowNodeRunning {
			continue
		}
		// 没有会话的运行中 Agent 仍然是一条活动执行：它占用执行唯一性，且
		// Router 不能把留言「绕过它」投给别人。别把 current_nodes 清空 ——
		// 清空会让 brief 看起来「没有活动执行」，Router 于是新开一轮（进程
		// 重启后节点还没来得及绑定会话就是这个现场）。改为如实报出来，
		// session_present=false，由 delivery / 工具闸门决定能不能投。
		execution.CurrentNodes = append(execution.CurrentNodes, RouterBriefNode{
			NodeID:         runflowNode.NodeID,
			Name:           runflowNode.NodeID,
			Status:         runflowNode.Status,
			SessionPresent: strings.TrimSpace(runflowNode.SessionKey) != "",
		})
	}
	return execution
}

func briefWorkflows(ctx context.Context, workflows *WorkflowStore) []RouterBriefWorkflow {
	if workflows == nil {
		return nil
	}
	available, err := workflows.ListAvailable(ctx)
	if err != nil {
		return nil
	}
	versions, _ := workflows.ListVersions(ctx)
	latest := make(map[string]string, len(versions))
	for _, version := range versions {
		if current := latest[version.WorkflowID]; current == "" || workflowVersionSeq(version.Version) > workflowVersionSeq(current) {
			latest[version.WorkflowID] = version.Version
		}
	}
	out := make([]RouterBriefWorkflow, 0, len(available))
	for _, meta := range available {
		if meta == nil {
			continue
		}
		latestVersion := latest[meta.ID]
		parameters := meta.Parameters
		sourceRunID := meta.SourceRunID
		briefName := meta.Name
		if wf, err := workflows.GetWorkflow(ctx, meta.ID); err == nil {
			if latestVersion == "" {
				latestVersion = canonicalVersionID(wf.ID, wf.Revision)
			}
			if len(wf.Parameters) > 0 {
				parameters = wf.Parameters
			}
			if strings.TrimSpace(wf.Name) != "" && strings.TrimSpace(briefName) == meta.ID {
				briefName = wf.Name
			}
		}
		out = append(out, RouterBriefWorkflow{
			ID:            meta.ID,
			Name:          truncateRouterText(briefName, 200),
			Description:   truncateRouterText(meta.Description, 500),
			UseCases:      truncateRouterList(meta.UseCases, 8, 100),
			Tags:          truncateRouterList(meta.Tags, 8, 100),
			Parameters:    cloneWorkflowParameters(parameters),
			SourceRunID:   sourceRunID,
			LatestVersion: latestVersion,
		})
		if len(out) >= routerBriefMaxWorkflows {
			break
		}
	}
	return out
}

func isActiveTaskStatus(status string) bool {
	// waiting_user/paused 已退休：旧语义（停住但占着这一轮）由 pending + open 行承载。
	switch status {
	case StatusRunning, StatusPending:
		return true
	default:
		return false
	}
}

func truncateRouterText(text string, limit int) string {
	text = strings.TrimSpace(text)
	if limit <= 0 || len(text) <= limit {
		return text
	}
	return strings.ToValidUTF8(text[:limit], "") + "…"
}

func truncateRouterList(items []string, maxItems, maxLen int) []string {
	if len(items) == 0 {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		item = truncateRouterText(item, maxLen)
		if item == "" {
			continue
		}
		out = append(out, item)
		if len(out) >= maxItems {
			break
		}
	}
	return out
}

const rfc3339 = "2006-01-02T15:04:05Z07:00"
