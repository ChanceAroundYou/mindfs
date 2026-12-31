package mindfs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

type projectHistoryArgs struct {
	MessageID    string
	Task         string
	Query        string
	AfterTime    string
	BeforeTime   string
	BeforeSeq    int64
	SnapshotSeq  int64
	Around       int
	BodyOffset   int
	AnswerOffset int
}

func projectHistoryRead(ctx context.Context, turn *ProjectContextTurn, store *TaskStore, a projectHistoryArgs) (string, error) {
	if strings.TrimSpace(a.MessageID) != "" && (a.Task != "" || a.Query != "" || a.AfterTime != "" || a.BeforeTime != "" || a.BeforeSeq != 0 || a.Around < 0 || a.Around > 4) || a.Task != "" && (a.Query != "" || a.AfterTime != "" || a.BeforeTime != "" || a.BeforeSeq != 0 || a.Around != 0 || a.BodyOffset != 0 || a.AnswerOffset != 0) || a.Around > 0 && a.MessageID == "" || a.BeforeSeq < 0 || a.SnapshotSeq < 0 || a.BodyOffset < 0 || a.AnswerOffset < 0 || (a.BodyOffset > 0 || a.AnswerOffset > 0) && a.MessageID == "" {
		return "", ErrProjectDialogResultInvalid
	}
	var after, beforeTime time.Time
	var err error
	if a.AfterTime != "" {
		after, err = time.Parse(time.RFC3339Nano, a.AfterTime)
		if err != nil {
			return "", ErrProjectDialogResultInvalid
		}
		a.AfterTime = after.UTC().Format(time.RFC3339Nano)
	}
	if a.BeforeTime != "" {
		beforeTime, err = time.Parse(time.RFC3339Nano, a.BeforeTime)
		if err != nil {
			return "", ErrProjectDialogResultInvalid
		}
		a.BeforeTime = beforeTime.UTC().Format(time.RFC3339Nano)
	}
	if a.AfterTime != "" && a.BeforeTime != "" && !after.Before(beforeTime) {
		return "", ErrProjectDialogResultInvalid
	}
	b := projectDialogMainBinding(turn)
	if a.Task != "" {
		filter, err := projectTaskFilter(a.Task)
		if err != nil {
			return "", err
		}
		filter.projectMain = &b
		filter.Limit = 2
		tasks, err := store.ListTasks(ctx, filter)
		if err != nil {
			return "", errors.New("PROJECT_HISTORY_UNAVAILABLE")
		}
		if len(tasks) != 1 {
			return "", ErrProjectDialogResultNotFound
		}
		original, err := splitOrigin(ctx, store, b, tasks[0].ID)
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrProjectDialogResultNotFound
		}
		if err != nil {
			return "", errors.New("PROJECT_HISTORY_UNAVAILABLE")
		}
		a.MessageID = original.ID
		a.Around = 2
	}
	if err := routerReplyLedgerForDB(store.db).ensureSchema(ctx); err != nil {
		return "", errors.New("PROJECT_HISTORY_UNAVAILABLE")
	}
	tx, err := store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return "", errors.New("PROJECT_HISTORY_UNAVAILABLE")
	}
	defer tx.Rollback()
	current, found, err := lookupProjectContext(ctx, tx, b.RootID, b.ProjectID, b.ContextKey)
	if err != nil || !found || current != b {
		return "", ErrProjectDialogResultTargetMismatch
	}
	// Use precisely the same binding for snapshot, anchor, neighbors and rows.
	const visible = `WITH visible AS (
 SELECT m.id,m.seq,m.body,m.created_at,m.reply_id,m.root_id,m.origin,i.state,i.turn_id,i.request_id,i.process_evidence
 FROM project_dialog_messages m JOIN project_inbox_messages i
 ON i.request_id='dialog:'||m.id AND i.root_id=m.root_id AND i.project_id=m.project_id AND i.body=m.body
 WHERE m.root_id=? AND m.project_id=? AND m.context_key=? AND m.owner_id=? AND m.origin=?
 AND m.source='workspace' AND m.timeline='project-main' AND i.task_id='' AND i.session_key=? AND i.binding_version=?
 UNION ALL
 SELECT id,seq,body,created_at,reply_id,root_id,origin,state,'','',''
 FROM project_dialog_messages WHERE root_id=? AND project_id=? AND context_key=? AND ` + visibleDelivery + `) `
	scoped := func(extra ...any) []any {
		return append([]any{b.RootID, b.ProjectID, b.ContextKey, b.OwnerID, ProjectDialogOriginUser, b.SessionKey, b.Revision, b.RootID, b.ProjectID, b.ContextKey, projectDeliveryOrigin, deliverySource(b), b.OwnerID, b.SessionKey, b.Revision}, extra...)
	}
	var snapshot int64
	if err := tx.QueryRowContext(ctx, visible+`SELECT COALESCE(MAX(seq),0) FROM visible`, scoped()...).Scan(&snapshot); err != nil {
		return "", errors.New("PROJECT_HISTORY_UNAVAILABLE")
	}
	// Cursors denote actual visible rows, not arbitrary global sequence numbers.
	// In particular, never silently move a stale snapshot to a different row.
	visibleSeq := func(seq int64) (bool, error) {
		var found bool
		err := tx.QueryRowContext(ctx, visible+`SELECT EXISTS(SELECT 1 FROM visible WHERE seq=?)`, scoped(seq)...).Scan(&found)
		return found, err
	}
	if a.SnapshotSeq > 0 {
		valid, err := visibleSeq(a.SnapshotSeq)
		if err != nil {
			return "", errors.New("PROJECT_HISTORY_UNAVAILABLE")
		}
		if !valid || a.SnapshotSeq > snapshot {
			return "", ErrProjectDialogResultInvalid
		}
		snapshot = a.SnapshotSeq
	}
	if a.BeforeSeq > 0 {
		valid, err := visibleSeq(a.BeforeSeq)
		if err != nil {
			return "", errors.New("PROJECT_HISTORY_UNAVAILABLE")
		}
		if !valid || a.BeforeSeq > snapshot {
			return "", ErrProjectDialogResultInvalid
		}
	}
	before := a.BeforeSeq
	if before == 0 {
		before = snapshot + 1
	}
	var aroundMin int64
	if a.MessageID != "" {
		var target int64
		err := tx.QueryRowContext(ctx, visible+`SELECT seq FROM visible WHERE id=? AND seq<=?`, scoped(strings.TrimPrefix(a.MessageID, "dialog:"), snapshot)...).Scan(&target)
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrProjectDialogResultNotFound
		}
		if err != nil {
			return "", errors.New("PROJECT_HISTORY_UNAVAILABLE")
		}
		aroundMin, before = target, target+1
		if a.Around > 0 {
			err := tx.QueryRowContext(ctx, visible+`SELECT
    COALESCE((SELECT seq FROM visible WHERE seq<=? ORDER BY seq DESC LIMIT 1 OFFSET ?),1),
    COALESCE((SELECT seq FROM visible WHERE seq>=? AND seq<=? ORDER BY seq LIMIT 1 OFFSET ?),?)+1`,
				scoped(target, a.Around, target, snapshot, a.Around, snapshot)...).Scan(&aroundMin, &before)
			if err != nil {
				return "", errors.New("PROJECT_HISTORY_UNAVAILABLE")
			}
		}
	}
	const querySQL = visible + `SELECT m.id,m.seq,m.body,m.created_at,m.state,m.origin,COALESCE(r.reply_id,''),COALESCE(r.body,''),COALESCE(r.created_at,'')
 FROM visible m LEFT JOIN router_reply_ledger r ON r.root_id=m.root_id AND r.scope_key=? AND m.state='processed'
 AND m.turn_id=m.request_id AND m.process_evidence='answer:'||m.id AND r.reply_id=m.process_evidence
 AND r.message_id=m.id AND r.turn_id=m.request_id AND r.reply_to_id=m.reply_id AND r.turn_kind='user' AND r.kind='say' AND trim(r.body)<>''
 WHERE m.seq<=? AND m.seq<? AND m.seq>=?
 AND (?='' OR instr(lower(m.body),lower(?))>0 OR instr(lower(COALESCE(r.body,'')),lower(?))>0)
 ORDER BY m.seq DESC LIMIT ?`
	type row struct {
		id                                                       string
		seq                                                      int64
		body, created, receipt, origin, replyID, reply, answered string
	}
	selected := make([]row, 0, 11)

	const candidatePage = 12
	for len(selected) < 11 {
		rows, err := tx.QueryContext(ctx, querySQL, scoped(projectDialogScopeKey(b.ProjectID, b.ContextKey), snapshot, before, aroundMin, a.Query, a.Query, a.Query, candidatePage)...)
		if err != nil {
			return "", errors.New("PROJECT_HISTORY_UNAVAILABLE")
		}
		batch := make([]row, 0, candidatePage)
		for rows.Next() {
			var x row
			if err := rows.Scan(&x.id, &x.seq, &x.body, &x.created, &x.receipt, &x.origin, &x.replyID, &x.reply, &x.answered); err != nil {
				rows.Close()
				return "", errors.New("PROJECT_HISTORY_UNAVAILABLE")
			}
			batch = append(batch, x)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return "", errors.New("PROJECT_HISTORY_UNAVAILABLE")
		}
		if err := rows.Close(); err != nil {
			return "", errors.New("PROJECT_HISTORY_UNAVAILABLE")
		}
		for _, x := range batch {
			created, err := time.Parse(time.RFC3339Nano, x.created)
			if err != nil {
				return "", errors.New("PROJECT_HISTORY_UNAVAILABLE")
			}
			if a.AfterTime != "" && created.Before(after) || a.BeforeTime != "" && !created.Before(beforeTime) {
				continue
			}
			if a.Query != "" {
				cleanBody, _ := redactRouterReadContent(x.body)
				cleanReply, _ := redactRouterReadContent(x.reply)
				needle := strings.ToLower(a.Query)
				if !strings.Contains(strings.ToLower(cleanBody), needle) && !strings.Contains(strings.ToLower(cleanReply), needle) {
					continue
				}
			}
			selected = append(selected, x)
			if len(selected) == 11 {
				break
			}
		}
		if len(batch) > 0 {
			before = batch[len(batch)-1].seq
		}
		if len(batch) < candidatePage || len(batch) == 0 {
			break
		}
	}
	items := make([]map[string]any, 0, 10)
	var oldest int64
	more := len(selected) > 10
	for _, x := range selected[:min(10, len(selected))] {
		oldest = x.seq
		bodyOffset, answerOffset := 0, 0
		if strings.TrimPrefix(a.MessageID, "dialog:") == x.id {
			bodyOffset, answerOffset = a.BodyOffset, a.AnswerOffset
		}
		if bodyOffset > 0 && !projectHistoryOffsetValid(x.body, bodyOffset) {
			return "", ErrProjectDialogResultInvalid
		}
		body, bodyNext := projectHistoryTextPage(x.body, bodyOffset)
		item := map[string]any{"message_id": x.id, "seq": x.seq, "role": "user", "created_at": x.created, "source": "project_dialog_messages", "body": body, "truncated": bodyNext > 0}
		if bodyNext > 0 {
			item["body_next_offset"] = bodyNext
		}
		if answerOffset > 0 && (x.origin == projectDeliveryOrigin || x.replyID == "" || x.receipt != string(ProjectInboxProcessed)) {
			return "", ErrProjectDialogResultInvalid
		}
		if x.origin == projectDeliveryOrigin {
			item["role"] = "router"
			item["source"] = projectDeliveryOrigin
		} else if x.replyID != "" && x.receipt == string(ProjectInboxProcessed) {
			if answerOffset > 0 && !projectHistoryOffsetValid(x.reply, answerOffset) {
				return "", ErrProjectDialogResultInvalid
			}
			answer, answerNext := projectHistoryTextPage(x.reply, answerOffset)
			answerItem := map[string]any{"reply_id": x.replyID, "role": "router", "created_at": x.answered, "source": "router_reply_ledger", "body": answer, "truncated": answerNext > 0}
			if answerNext > 0 {
				answerItem["body_next_offset"] = answerNext
			}
			item["answer"] = answerItem
		} else {
			item["answer_state"] = projectHistoryAnswerState(x.receipt)
		}
		items = append(items, item)
	}
	if len(items) > 0 {
		for i, j := 0, len(items)-1; i < j; i, j = i+1, j-1 {
			items[i], items[j] = items[j], items[i]
		}
	}
	out := map[string]any{"view": "history", "project_id": b.ProjectID, "root_id": b.RootID, "binding_revision": b.Revision, "root_instance": b.RootInstance, "snapshot_seq": snapshot, "items": items, "truncated": more, "source": "project_dialog_messages+router_reply_ledger", "answer_state": "live_receipt_state"}
	if more {
		out["before_seq"] = oldest
	}
	if a.MessageID != "" {
		out["around_message_id"] = strings.TrimPrefix(a.MessageID, "dialog:")
	}
	if a.Query != "" {
		out["query"] = a.Query
	}
	if a.Task != "" {
		out["task"] = a.Task
	}
	if a.AfterTime != "" {
		out["after_time"] = a.AfterTime
	}
	if a.BeforeTime != "" {
		out["before_time"] = a.BeforeTime
	}
	return marshalRouterToolJSON(out)
}

func projectHistoryTextPage(s string, offset int) (string, int) {
	clean, _ := redactRouterReadContent(s)
	runes := []rune(clean)
	if offset > len(runes) {
		return "", 0
	}
	end := min(len(runes), offset+48000)
	next := 0
	if end < len(runes) {
		next = end
	}
	return string(runes[offset:end]), next
}

func projectHistoryAnswerState(receipt string) string {
	switch receipt {
	case string(ProjectInboxReceived), string(ProjectInboxConsumed):
		return "awaiting_answer"
	case string(ProjectInboxRevoked):
		return "revoked"
	case string(ProjectInboxProcessed):
		return "answer_unavailable"
	default:
		return fmt.Sprintf("receipt_%s", receipt)
	}
}

// Offsets count runes after redaction, exactly as the returned page does.
func projectHistoryOffsetValid(s string, offset int) bool {
	clean, _ := redactRouterReadContent(s)
	return offset >= 0 && offset < len([]rune(clean))
}
