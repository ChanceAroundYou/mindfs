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

// attachPendingApproval 填 TaskPendingApproval：每个任务至多一条，取最新一张仍在
// waiting_user 的 human_gate 审批卡或 Router 提问卡。gate 优先于 question —— 审批
// 未决时再弹提问没有意义，且用户看到 gate 才知道要进任务详情点批准/退回。
func (s *TaskStore) attachPendingApproval(ctx context.Context, tasks []Task) {
	index, placeholders, args := taskPlaceholders(tasks, 3)
	args = append(args, ActivityStatusWaitingUser, ActivityTypeHumanGate, ActivityTypeQuestion)
	rows, err := s.db.QueryContext(ctx,
		`SELECT task_id, id, type, body, payload_json, created_at, hidden FROM task_activities
		 WHERE task_id IN (`+strings.Join(placeholders, ",")+`)
		   AND status = ? AND type IN (?, ?) AND hidden = 0
		 ORDER BY created_at DESC, rowid DESC`, args...)
	if err != nil {
		log.Printf("[kanban] scan pending approval: %v", err)
		return
	}
	defer rows.Close()
	gateSeen := make(map[string]bool, len(tasks))
	for rows.Next() {
		var (
			taskID, id, actType, body, payloadJSON, createdAt string
			hidden                                            int
		)
		if err := rows.Scan(&taskID, &id, &actType, &body, &payloadJSON, &createdAt, &hidden); err != nil {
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
			Title:      strings.TrimSpace(body),
			CreatedAt:  createdAt,
		}
		if actType == ActivityTypeHumanGate {
			if gateSeen[taskID] {
				continue
			}
			gateSeen[taskID] = true
			approval.Kind = "gate"
			approval.NodeName = humanGateNodeName(payloadJSON)
		}
		tasks[i].PendingApproval = approval
	}
	if err := rows.Err(); err != nil {
		log.Printf("[kanban] attach pending approval: %v", err)
	}
}

// humanGateNodeName 从审批卡 payload 读节点名；解析失败就留空，让前端退回通用文案。
func humanGateNodeName(payloadJSON string) string {
	if strings.TrimSpace(payloadJSON) == "" {
		return ""
	}
	var payload struct {
		NodeName string `json:"node_name"`
	}
	if err := json.Unmarshal([]byte(payloadJSON), &payload); err != nil {
		return ""
	}
	return strings.TrimSpace(payload.NodeName)
}

// attachLatestAttention 取每个任务最新一条非 hidden、需要用户动作的提醒。
// 存量行没有 severity，原样透传空串，让前端唯一的归一口径（attentionSeverityColor）
// 决定颜色；class 为空也按 needs_you 处理。诊断层只进详情页折叠，不出卡片。
//
// 完成证据行（completionEvidenceIDPrefix）即使存量数据里 class 为空也一律跳过：
// 它的正文带着完整 result_summary，而卡片已由 result_summary 呈现同一段摘要。
// 这里只改默认投影，不改写、不迁移历史行。
func (s *TaskStore) attachLatestAttention(ctx context.Context, tasks []Task) {
	index, placeholders, args := taskPlaceholders(tasks, 3)
	args = append(args, ActivityTypeAttention, ActivityClassNeedsYou, completionEvidenceIDPrefix+"%")
	rows, err := s.db.QueryContext(ctx,
		`SELECT task_id, body, severity, created_at FROM task_activities
		 WHERE task_id IN (`+strings.Join(placeholders, ",")+`)
		   AND type = ? AND hidden = 0 AND (class = '' OR class = ?)
		   AND id NOT LIKE ?
		 ORDER BY created_at DESC, rowid DESC`, args...)
	if err != nil {
		log.Printf("[kanban] attach latest attention: %v", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var taskID, body, severity, createdAt string
		if err := rows.Scan(&taskID, &body, &severity, &createdAt); err != nil {
			log.Printf("[kanban] scan latest attention: %v", err)
			return
		}
		i, ok := index[taskID]
		if !ok || tasks[i].LatestAttention != nil {
			continue
		}
		tasks[i].LatestAttention = &TaskLatestAttention{
			Body:      strings.TrimSpace(body),
			Severity:  strings.TrimSpace(severity),
			CreatedAt: createdAt,
		}
	}
	if err := rows.Err(); err != nil {
		log.Printf("[kanban] attach latest attention: %v", err)
	}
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
