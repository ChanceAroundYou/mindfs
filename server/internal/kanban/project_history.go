package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

type projectHistoryArgs struct {
	MessageID    string
	Query        string
	BeforeSeq    int64
	SnapshotSeq  int64
	Around       int
	BodyOffset   int
	AnswerOffset int
}

func projectHistoryRead(ctx context.Context, turn *ProjectContextTurn, store *TaskStore, a projectHistoryArgs) (string, error) {
	if strings.TrimSpace(a.MessageID) != "" && (a.Query != "" || a.BeforeSeq != 0 || a.Around < 0 || a.Around > 4) || a.Around > 0 && a.MessageID == "" || a.BeforeSeq < 0 || a.SnapshotSeq < 0 || a.BodyOffset < 0 || a.AnswerOffset < 0 || (a.BodyOffset > 0 || a.AnswerOffset > 0) && a.MessageID == "" {
		return "", ErrProjectDialogResultInvalid
	}
	b := projectDialogMainBinding(turn)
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
	var snapshot int64
	if a.SnapshotSeq == 0 {
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq),0) FROM project_dialog_messages WHERE root_id=? AND project_id=? AND context_key=? AND owner_id=?`, b.RootID, b.ProjectID, b.ContextKey, b.OwnerID).Scan(&snapshot); err != nil {
			return "", errors.New("PROJECT_HISTORY_UNAVAILABLE")
		}
	} else {
		snapshot = a.SnapshotSeq
	}
	before := a.BeforeSeq
	var aroundMin, aroundMax int64
	if before == 0 {
		before = snapshot + 1
	}
	if a.MessageID != "" {
		var target int64
		if err := tx.QueryRowContext(ctx, `SELECT seq FROM project_dialog_messages WHERE id=? AND root_id=? AND project_id=? AND context_key=? AND owner_id=? AND origin=? AND source='workspace' AND timeline='project-main' AND seq<=?`, strings.TrimPrefix(a.MessageID, "dialog:"), b.RootID, b.ProjectID, b.ContextKey, b.OwnerID, ProjectDialogOriginUser, snapshot).Scan(&target); err != nil {
			return "", ErrProjectDialogResultNotFound
		}
		aroundMin, aroundMax = target, target
		if a.Around > 0 {
			base := `root_id=? AND project_id=? AND context_key=? AND owner_id=? AND origin=? AND source='workspace' AND timeline='project-main'`
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT seq FROM project_dialog_messages WHERE `+base+` AND seq<=? ORDER BY seq DESC LIMIT 1 OFFSET ?),1)`, b.RootID, b.ProjectID, b.ContextKey, b.OwnerID, ProjectDialogOriginUser, target, a.Around).Scan(&aroundMin); err != nil {
				return "", errors.New("PROJECT_HISTORY_UNAVAILABLE")
			}
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT seq FROM project_dialog_messages WHERE `+base+` AND seq>=? AND seq<=? ORDER BY seq ASC LIMIT 1 OFFSET ?),?)`, b.RootID, b.ProjectID, b.ContextKey, b.OwnerID, ProjectDialogOriginUser, target, snapshot, a.Around, snapshot).Scan(&aroundMax); err != nil {
				return "", errors.New("PROJECT_HISTORY_UNAVAILABLE")
			}
		}
		before = aroundMax + 1
	}
	querySQL := `SELECT m.id,m.seq,m.body,m.created_at,i.state,COALESCE(r.reply_id,''),COALESCE(r.body,''),COALESCE(r.created_at,'')
FROM project_dialog_messages m JOIN project_inbox_messages i ON i.request_id='dialog:'||m.id AND i.root_id=m.root_id AND i.project_id=m.project_id
LEFT JOIN router_reply_ledger r ON r.root_id=m.root_id AND r.scope_key=? AND i.state='processed' AND i.turn_id=i.request_id AND i.process_evidence='answer:'||m.id AND r.reply_id=i.process_evidence AND r.message_id=m.id AND r.turn_id=i.request_id AND r.reply_to_id=m.reply_id AND r.turn_kind='user' AND r.kind='say' AND trim(r.body)<>''
WHERE m.root_id=? AND m.project_id=? AND m.context_key=? AND m.owner_id=? AND m.origin=? AND m.source='workspace' AND m.timeline='project-main'
 AND m.seq<=? AND m.seq<? AND i.task_id='' AND i.session_key=? AND i.binding_version=? AND i.body=m.body
	 AND (?='' OR instr(lower(m.body),lower(?))>0 OR instr(lower(COALESCE(r.body,'')),lower(?))>0) AND (?=0 OR m.seq>=?)
	ORDER BY m.seq DESC LIMIT ? OFFSET ?`
	type row struct {
		id                                               string
		seq                                              int64
		body, created, receipt, replyID, reply, answered string
	}
	selected := make([]row, 0, 11)
	candidateOffset := 0
	const candidatePage = 128
	for len(selected) < 11 {
		rows, err := tx.QueryContext(ctx, querySQL, projectDialogScopeKey(b.ProjectID, b.ContextKey), b.RootID, b.ProjectID, b.ContextKey, b.OwnerID, ProjectDialogOriginUser, snapshot, before, b.SessionKey, b.Revision, a.Query, a.Query, a.Query, aroundMin, aroundMin, candidatePage, candidateOffset)
		if err != nil {
			return "", errors.New("PROJECT_HISTORY_UNAVAILABLE")
		}
		batch := make([]row, 0, candidatePage)
		for rows.Next() {
			var x row
			if err := rows.Scan(&x.id, &x.seq, &x.body, &x.created, &x.receipt, &x.replyID, &x.reply, &x.answered); err != nil {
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
		candidateOffset += len(batch)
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
		body, bodyNext := projectHistoryTextPage(x.body, bodyOffset)
		item := map[string]any{"message_id": x.id, "seq": x.seq, "role": "user", "created_at": x.created, "source": "project_dialog_messages", "body": body, "truncated": bodyNext > 0}
		if bodyNext > 0 {
			item["body_next_offset"] = bodyNext
		}
		if x.replyID != "" && x.receipt == string(ProjectInboxProcessed) {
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
