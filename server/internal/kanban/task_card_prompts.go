package kanban

import (
	"context"
	"encoding/json"
	"log"
	"strings"
)

// TaskRouterAsk 是任务卡上的 Router 提问角标。
//
// 判据与会话 worker 透传的 ask 不同：
//   - Router 自己派发的提问卡由 applyRouteAskUser 落库，session_key 为空（Router
//     不在任何会话里）；
//   - worker 透传的 ask 是会话里的 tool call 提问卡，session_key 非空，真值源是
//     pending_asks（G-WTQ 前还写过 aux_flags.ask_user_waiting，该旗已退役）。
//
// 两者同时存在时各显示各的：这里只报 Router 侧。
type TaskRouterAsk struct {
	Count int `json:"count"`
	// Since 是本任务最早一张仍未回答的 Router 提问卡时间。
	Since string `json:"since,omitempty"`
	// Question 取最新一张提问卡的正文，供卡片 tooltip 直接显示问题。
	Question string `json:"question,omitempty"`
}

// TaskLatestAttention 是任务卡上的最新提醒。Body 就是对话里那条提醒正文，
// Severity 沿用 attention 行的 info/warning/error（存量行为空，前端按 info 着色）。
type TaskLatestAttention struct {
	Body      string `json:"body"`
	Severity  string `json:"severity,omitempty"`
	CreatedAt string `json:"created_at,omitempty"`
}

// TaskPendingApproval 是任务卡上的「等你动手」角标：工作流 human_gate 的等待审批
// 或 Router 提问。Kind 取 "gate"/"question"，与 RouterAsk（只认 question）互补 ——
// 前端据此决定图标与文案，服务端不重算语义。
type TaskPendingApproval struct {
	Kind       string `json:"kind"`
	ActivityID string `json:"activity_id"`
	// Title 是审批/提问的正文，供卡片 tooltip 直接显示。
	Title string `json:"title,omitempty"`
	// NodeName 只有 human_gate 有值：等待审批的工作流节点名。
	NodeName  string `json:"node_name,omitempty"`
	CreatedAt string `json:"created_at,omitempty"`
}

// attachCardPrompts 给一批任务补卡片派生字段，一次查询覆盖整页。
func (s *TaskStore) attachCardPrompts(ctx context.Context, tasks []Task) {
	if s == nil || len(tasks) == 0 {
		return
	}
	s.attachRouterAsk(ctx, tasks)
	s.attachPendingApproval(ctx, tasks)
	s.attachLatestAttention(ctx, tasks)
}

// attachRouterAsk 派生 router_ask 徽章：真值是仍开着的 Router 提问待办
// （pending_asks，source=router）。Router 自己派发的提问只落待办，不再写
// 提问活动行；会话 worker 的透传 ask 是 source=session 的另一条待办，不进
// 这个徽章。
func (s *TaskStore) attachRouterAsk(ctx context.Context, tasks []Task) {
	index, placeholders, args := taskPlaceholders(tasks, 2)
	args = append(args, string(PendingAskKindQuestion), string(PendingAskSourceRouter))
	rows, err := s.db.QueryContext(ctx,
		`SELECT task_id, id, questions_json, created_at FROM pending_asks
		 WHERE task_id IN (`+strings.Join(placeholders, ",")+`)
		   AND kind = ? AND source = ? AND status IN ('pending','answering')
		 ORDER BY created_at ASC, rowid ASC`, args...)
	if err != nil {
		log.Printf("[kanban] attach router ask: %v", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var taskID, id, questionsJSON, createdAt string
		if err := rows.Scan(&taskID, &id, &questionsJSON, &createdAt); err != nil {
			log.Printf("[kanban] scan router ask: %v", err)
			return
		}
		i, ok := index[taskID]
		if !ok {
			continue
		}
		if tasks[i].RouterAsk == nil {
			tasks[i].RouterAsk = &TaskRouterAsk{Since: createdAt}
		}
		tasks[i].RouterAsk.Count++
		// 行按 created_at 升序；最后写入的正文就是最新那条提问。
		if question := firstPendingAskQuestion(questionsJSON); question != "" {
			tasks[i].RouterAsk.Question = question
		}
	}
	if err := rows.Err(); err != nil {
		log.Printf("[kanban] attach router ask: %v", err)
	}
}

// firstPendingAskQuestion 从待办的 questions_json 里取第一题正文；解析失败
// 就留空，让前端退回通用文案。
func firstPendingAskQuestion(questionsJSON string) string {
	var questions []struct {
		Question string `json:"question"`
	}
	if err := json.Unmarshal([]byte(questionsJSON), &questions); err != nil {
		return ""
	}
	for _, question := range questions {
		if strings.TrimSpace(question.Question) != "" {
			return question.Question
		}
	}
	return ""
}

// attachPendingApproval 填 TaskPendingApproval：每个任务至多一条，取最新一条仍在
// 开放态的工作流 gate 审批待办或 Router 提问待办。gate 优先于 question —— 审批
// 未决时再弹提问没有意义，且用户看到 gate 才知道要进任务详情点批准/退回。
//
// 真值是 pending_asks：gate 等待由 ensureWorkflowGatePendingAsk 物化、决议时由
// settleWorkflowGatePendingAsk 收口；Router 提问只落 source=router 的待办。活动
// 流已退役，这里不再查询 task_activities。
func (s *TaskStore) attachPendingApproval(ctx context.Context, tasks []Task) {
	index, placeholders, args := taskPlaceholders(tasks, 2)
	args = append(args, string(PendingAskSourceWorkflowGate), string(PendingAskKindApproval),
		string(PendingAskSourceRouter), string(PendingAskKindQuestion))
	rows, err := s.db.QueryContext(ctx,
		`SELECT task_id, id, source, action_summary, action_payload_json, questions_json, created_at
		 FROM pending_asks
		 WHERE task_id IN (`+strings.Join(placeholders, ",")+`)
		   AND ((source = ? AND kind = ?) OR (source = ? AND kind = ?))
		   AND status IN ('pending','answering')
		 ORDER BY created_at DESC, rowid DESC`, args...)
	if err != nil {
		log.Printf("[kanban] scan pending approval: %v", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var (
			taskID, id, source, summary, payloadJSON, questionsJSON, createdAt string
		)
		if err := rows.Scan(&taskID, &id, &source, &summary, &payloadJSON, &questionsJSON, &createdAt); err != nil {
			log.Printf("[kanban] scan pending approval row: %v", err)
			return
		}
		i, ok := index[taskID]
		if !ok || tasks[i].PendingApproval != nil {
			continue
		}
		approval := &TaskPendingApproval{
			Kind:       "question",
			ActivityID: id,
			Title:      strings.TrimSpace(summary),
			CreatedAt:  createdAt,
		}
		if source == string(PendingAskSourceWorkflowGate) {
			approval.Kind = "gate"
			approval.NodeName = workflowGateApprovalNodeName(payloadJSON)
			if approval.Title == "" {
				approval.Title = "等待你确认：" + approval.NodeName
			}
		}
		if approval.Kind == "question" {
			if question := firstPendingAskQuestion(questionsJSON); question != "" {
				approval.Title = question
			}
		}
		if approval.Title == "" {
			continue
		}
		tasks[i].PendingApproval = approval
	}
	if err := rows.Err(); err != nil {
		log.Printf("[kanban] attach pending approval: %v", err)
	}
}

// workflowGateApprovalNodeName 从待办的 action_payload_json 读节点名。节点名在
// 物化待办时冻结进载荷，卡片显示用它，不必回查工作流图；老载荷没有这个键时
// 退回节点 id，再退回空串让前端用通用文案。
func workflowGateApprovalNodeName(payloadJSON string) string {
	if strings.TrimSpace(payloadJSON) == "" {
		return ""
	}
	var payload struct {
		NodeName string `json:"node_name"`
		NodeID   string `json:"node_id"`
	}
	if err := json.Unmarshal([]byte(payloadJSON), &payload); err != nil {
		return ""
	}
	if name := strings.TrimSpace(payload.NodeName); name != "" {
		return name
	}
	return strings.TrimSpace(payload.NodeID)
}

// attachLatestAttention 填 TaskLatestAttention：任务是「出事了但还没终态」或
// 「已经失败」时，卡片要有一句能解释状态的话。真值是任务级 last_error 与
// runflow 失败事件，不再是活动流里的 attention 行 —— 那些行已随活动流退役。
//
// 优先 last_error（它已经是收口后的唯一任务级错误字段，含收尾失败、worktree
// 冲突、关联会话被删）；没有它时取该任务当前 Runflow 最新一条失败事件。
func (s *TaskStore) attachLatestAttention(ctx context.Context, tasks []Task) {
	severity := "warning"
	for i := range tasks {
		if body := strings.TrimSpace(tasks[i].LastError); body != "" {
			if isTerminalStatus(tasks[i].Status) {
				severity = "error"
			}
			tasks[i].LatestAttention = &TaskLatestAttention{Body: body, Severity: severity}
		}
	}
	s.attachRunflowFailureAttention(ctx, tasks)
}

// attachRunflowFailureAttention 给还没有 last_error 的任务补一条失败提醒：
// 取它当前 Runflow 最新一条失败事件正文。任务已经带着 last_error 时不覆盖 ——
// 那是收口后的结论，比单条节点失败更能解释任务状态。
func (s *TaskStore) attachRunflowFailureAttention(ctx context.Context, tasks []Task) {
	if len(tasks) == 0 {
		return
	}
	// 索引按入参数组建，命中时才能直接写回 tasks；已有提醒的任务在循环里跳过。
	index, placeholders, args := taskPlaceholders(tasks, 3)
	args = append(args, WorkflowEventNodeFailed, WorkflowEventRunFailed, WorkflowEventNodeBlocked)
	rows, err := s.db.QueryContext(ctx,
		`SELECT r.task_id, e.type, e.payload_json, e.created_at
		 FROM runflow_events e JOIN runflows r ON r.id = e.run_id
		 WHERE r.task_id IN (`+strings.Join(placeholders, ",")+`) AND e.type IN (?, ?, ?)
		 ORDER BY e.created_at DESC, e.seq DESC`, args...)
	if err != nil {
		log.Printf("[kanban] scan runflow attention: %v", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var taskID, eventType, payloadJSON, createdAt string
		if err := rows.Scan(&taskID, &eventType, &payloadJSON, &createdAt); err != nil {
			log.Printf("[kanban] scan runflow attention row: %v", err)
			return
		}
		i, ok := index[taskID]
		if !ok || tasks[i].LatestAttention != nil {
			continue
		}
		body := workflowFailureAttentionBody(eventType, payloadJSON)
		if body == "" {
			continue
		}
		tasks[i].LatestAttention = &TaskLatestAttention{
			Body: body, Severity: "warning", CreatedAt: createdAt,
		}
	}
	if err := rows.Err(); err != nil {
		log.Printf("[kanban] scan runflow attention: %v", err)
	}
}

// workflowFailureAttentionBody 从失败事件载荷取一句人能读懂的原因。
func workflowFailureAttentionBody(eventType, payloadJSON string) string {
	var payload struct {
		Error  string `json:"error"`
		Reason string `json:"reason"`
	}
	_ = json.Unmarshal([]byte(payloadJSON), &payload)
	body := strings.TrimSpace(payload.Error)
	if body == "" {
		body = strings.TrimSpace(payload.Reason)
	}
	if body == "" {
		return ""
	}
	if eventType == WorkflowEventRunFailed {
		return "执行失败：" + body
	}
	return body
}

func taskPlaceholders(tasks []Task, extraArgs int) (map[string]int, []string, []any) {
	index := make(map[string]int, len(tasks))
	placeholders := make([]string, 0, len(tasks))
	args := make([]any, 0, len(tasks)+extraArgs)
	for i, task := range tasks {
		index[task.ID] = i
		placeholders = append(placeholders, "?")
		args = append(args, task.ID)
	}
	return index, placeholders, args
}
