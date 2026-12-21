package kanban

// 新运行时的用户留言真值（G-WTQ runtime5）：用户留言不再落 task_activities，
// message_queue 行被消费后即删 —— 唯一持久副本是 router_decisions.brief_json
// 里的 trigger.user_message（正文按 routerBriefTriggerBodyLimit 截断）。本文件
// 提供对该真值的只读查询，供完成复核、回合摘要、事件简报与启动对账使用；
// 没有任何写路径。旧库的用户留言仍留在 task_activities，读兼容由调用方显式
// 回落（见各调用点的 legacy 注释）。

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"
)

// routerUserMessageRecord 是一条持久化的用户留言投影：ID 即 message_queue
// 消息 ID，At 是留言时间（brief 缺时刻时退回决策落库时间）。
type routerUserMessageRecord struct {
	ID                string
	Body              string
	WorkflowChoice    string
	WorkflowVersionID string
	At                time.Time
}

// routerBriefWithTrigger 只解析触发段：brief 其余内容与留言真值无关。
type routerBriefWithTrigger struct {
	Trigger RouterBriefTrigger `json:"trigger"`
}

// listRouterUserMessages 按创建序返回该任务由用户留言触发的决策载荷。没有
// user_message 触发的决策（事件回合等）直接跳过；单条 brief 解析失败不拦整表
// —— 缺的只是那一条留言的背景，不是全部历史。
func listRouterUserMessages(ctx context.Context, db *sql.DB, taskID string) ([]routerUserMessageRecord, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT brief_json, created_at FROM router_decisions
		WHERE task_id = ? AND trigger_kind = ? ORDER BY created_at ASC, id ASC`,
		taskID, string(RouterTriggerUserMessage))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []routerUserMessageRecord
	for rows.Next() {
		var raw, createdRaw string
		if err := rows.Scan(&raw, &createdRaw); err != nil {
			return nil, err
		}
		var parsed routerBriefWithTrigger
		if err := json.Unmarshal([]byte(raw), &parsed); err != nil || parsed.Trigger.UserMessage == nil {
			continue
		}
		message := parsed.Trigger.UserMessage
		if strings.TrimSpace(message.ID) == "" || strings.TrimSpace(message.Body) == "" {
			continue
		}
		at := parseRouterTime(strings.TrimSpace(message.At))
		if at.IsZero() {
			at = parseRouterTime(createdRaw)
		}
		out = append(out, routerUserMessageRecord{
			ID:                message.ID,
			Body:              message.Body,
			WorkflowChoice:    message.WorkflowChoice,
			WorkflowVersionID: message.WorkflowVersionID,
			At:                at,
		})
	}
	return out, rows.Err()
}

// latestRouterUserMessage 返回该任务最近一条持久化用户留言；没有时 false。
func latestRouterUserMessage(ctx context.Context, db *sql.DB, taskID string) (routerUserMessageRecord, bool) {
	messages, err := listRouterUserMessages(ctx, db, taskID)
	if err != nil || len(messages) == 0 {
		return routerUserMessageRecord{}, false
	}
	return messages[len(messages)-1], true
}

// precedingRouterUserMessage 返回 at 之前（同一时刻按落库序在前）最近一条用户
// 留言；excludeID 命中 message_queue 消息 ID 时跳过那条。没有时 false。
func precedingRouterUserMessage(ctx context.Context, db *sql.DB, taskID string, at time.Time, excludeID string) (routerUserMessageRecord, bool) {
	excludeID = strings.TrimSpace(excludeID)
	messages, err := listRouterUserMessages(ctx, db, taskID)
	if err != nil {
		return routerUserMessageRecord{}, false
	}
	var found routerUserMessageRecord
	ok := false
	for _, message := range messages {
		if excludeID != "" && message.ID == excludeID {
			continue
		}
		if message.At.After(at) {
			continue
		}
		found, ok = message, true
	}
	return found, ok
}

// routerUserMessageByID 在该任务的决策里按 message_queue 消息 ID 反查一条留言：
// 事件简报的 user_activity_id 在新运行时就是消息 ID，用它补回原始正文。
func routerUserMessageByID(ctx context.Context, db *sql.DB, taskID, messageID string) (routerUserMessageRecord, bool) {
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return routerUserMessageRecord{}, false
	}
	records, err := listRouterUserMessages(ctx, db, taskID)
	if err != nil {
		return routerUserMessageRecord{}, false
	}
	for _, record := range records {
		if record.ID == messageID {
			return record, true
		}
	}
	return routerUserMessageRecord{}, false
}

// routerUserMessageActivity 把持久化留言投影成旧调用方期望的 TaskActivity 形状：
// 只填新运行时真能给字段（ID/正文/时间/workflow 选择），Status/Purpose 等旧
// 字段留空 —— 调用方只读 ID/Body/CreatedAt/WorkflowChoice，不读状态语义。
func routerUserMessageActivity(record routerUserMessageRecord) *TaskActivity {
	return &TaskActivity{
		ID:                record.ID,
		Type:              ActivityTypeUserComment,
		Author:            record.ID,
		Role:              RoleUser,
		Body:              record.Body,
		WorkflowChoice:    record.WorkflowChoice,
		WorkflowVersionID: record.WorkflowVersionID,
		CreatedAt:         record.At,
	}
}