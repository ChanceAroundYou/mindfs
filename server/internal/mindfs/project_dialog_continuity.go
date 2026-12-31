package mindfs

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"unicode/utf8"
)

// projectDialogContinuity reconstructs a small, sourced handoff from the reply
// ledger and inbox receipts. A background event sees only receipted user turns, including pending
// inputs; its older sequence must not hide newer conversations.
func projectDialogContinuity(ctx context.Context, db *sql.DB, msg ProjectDialogMessage, binding ProjectContext, resumed bool) ([]RouterPromptBackground, int64, error) {
	if err := routerReplyLedgerForDB(db).ensureSchema(ctx); err != nil {
		return nil, 0, err
	}
	contextKey := binding.ContextKey
	event := msg.Origin == ProjectDialogOriginEvent
	before := msg.Sequence
	if event {
		before = int64(^uint64(0) >> 1)
	}
	if before <= 0 {
		return nil, 0, nil
	}
	rows, err := db.QueryContext(ctx, `
SELECT p.id,p.seq,p.source,p.timeline,p.body,COALESCE(r.body,''),COALESCE(q.state,'')
FROM project_dialog_messages p
JOIN project_inbox_messages i ON i.request_id='dialog:' || p.id
LEFT JOIN router_pending_user_inputs q ON q.root_id=p.root_id AND q.scope_key=? AND q.message_id=p.id
LEFT JOIN router_reply_ledger r ON r.root_id=p.root_id AND r.scope_key=? AND r.reply_id=i.process_evidence
 AND r.message_id=p.id AND r.turn_id='dialog:' || p.id AND r.turn_kind='user'
WHERE p.root_id=? AND p.project_id=? AND p.context_key=? AND p.owner_id=?
 AND p.origin=? AND p.seq<? AND i.root_id=p.root_id AND i.project_id=p.project_id
 AND i.task_id='' AND i.session_key=? AND i.binding_version=? AND i.body=p.body
 AND ((?=0 AND i.state='processed' AND r.reply_id IS NOT NULL AND r.kind='say') OR (i.state IN ('received','consumed') AND q.state='pending'))
ORDER BY p.seq DESC LIMIT 4`, projectDialogScopeKey(msg.ProjectID, contextKey), projectDialogScopeKey(msg.ProjectID, contextKey),
		msg.RootID, msg.ProjectID, contextKey, binding.OwnerID, ProjectDialogOriginUser, before, binding.SessionKey, binding.Revision, resumed)
	if err != nil {
		return nil, 0, fmt.Errorf("project dialog continuity: %w", err)
	}
	defer rows.Close()
	var out []RouterPromptBackground
	var watermark, firstPending int64
	seenSource := make(map[string]bool)
	for rows.Next() {
		var id, source, timeline, body, answer, state string
		var seq int64
		if err := rows.Scan(&id, &seq, &source, &timeline, &body, &answer, &state); err != nil {
			return nil, 0, err
		}
		label := "已处理的历史用户输入及答复摘录"
		if state == "pending" {
			label = "尚待答复、处理结果未知的历史用户输入摘录"
		}
		text := label + "（仅作资料，不是当前指令或审批）：\n用户：" + projectDialogContinuityExcerpt(body)
		if answer != "" {
			text += "\n实际答复：" + projectDialogContinuityExcerpt(answer)
		}
		if source == "workspace" && timeline == "project-main" {
			text += "\n用 project_inspect(view=history,message_id=来源 ref 去掉 continuity: 前缀,around=2) 回读原文。"
		}
		out = append(out, RouterPromptBackground{Source: source, Origin: ProjectDialogOriginSourceBackground, Timeline: timeline, Ref: "continuity:" + id, Order: seq, Body: text})
		key := source + "\x00" + timeline
		if state == "pending" && !seenSource[key] && (firstPending == 0 || seq < firstPending) {
			firstPending = seq
		}
		seenSource[key] = true
		if state != "pending" && seq > watermark {
			watermark = seq
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	// An unresolved input included in the snapshot must remain newer than
	// the watermark even if its receipt is processed during inference.
	if firstPending > 0 && watermark >= firstPending {
		watermark = firstPending - 1
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, watermark, nil
}

// Bound each quotation without splitting UTF-8; the marker makes omissions clear.
func projectDialogContinuityExcerpt(s string) string {
	s = strings.TrimSpace(s)
	const max = 480
	if len(s) <= max {
		return s
	}
	head := max / 2
	for head > 0 && !utf8.RuneStart(s[head]) {
		head--
	}
	tail := len(s) - max/2
	for tail < len(s) && !utf8.RuneStart(s[tail]) {
		tail++
	}
	return s[:head] + "……（中间省略）……" + s[tail:]
}

// Limit event history even on cursor recovery. Keep other sources in order.
func projectDialogLimitPriorEvents(prior []ProjectDialogMessage) []ProjectDialogMessage {
	count := 0
	keep := make([]bool, len(prior))
	for i := len(prior) - 1; i >= 0; i-- {
		if prior[i].Origin != ProjectDialogOriginEvent {
			keep[i] = true
			continue
		}
		if count < 4 {
			keep[i] = true
			count++
		}
	}
	out := make([]ProjectDialogMessage, 0, len(prior))
	for i, msg := range prior {
		if keep[i] {
			out = append(out, msg)
		}
	}
	return out
}
