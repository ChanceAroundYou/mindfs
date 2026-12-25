package kanban

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Project Router 2b：回复账本。
//
// 回复标识把「同一次显式发送」和「同文的新回复」分开：
//   - 同一次发送重投/重试使用同一 reply_id，只落一条记录、只投影一次；
//   - 新回合即使正文完全相同，只要来源消息/回合或显式 reply_id 不同，就是新的行；
//   - 用户、事件、修复回合分别标记 turn_kind，事件回合不会覆盖待答用户输入。

type RouterReplyTurnKind string

const (
	RouterReplyTurnUser   RouterReplyTurnKind = "user"
	RouterReplyTurnEvent  RouterReplyTurnKind = "event"
	RouterReplyTurnRepair RouterReplyTurnKind = "repair"
)

const (
	RouterReplyStateRecorded  = "recorded"
	RouterReplyStateProjected = "projected"
	RouterReplyStateApplied   = "applied"
)

type RouterReplyRecord struct {
	RootID    string              `json:"root_id"`
	ScopeKey  string              `json:"scope_key"`
	ReplyID   string              `json:"reply_id"`
	TurnID    string              `json:"turn_id"`
	TurnKind  RouterReplyTurnKind `json:"turn_kind"`
	MessageID string              `json:"message_id,omitempty"`
	ReplyToID string              `json:"reply_to_id,omitempty"`
	Source    string              `json:"source,omitempty"`
	Kind      string              `json:"kind,omitempty"`
	Body      string              `json:"body,omitempty"`
	ActionKey string              `json:"action_key,omitempty"`
	State     string              `json:"state"`
	Seq       int                 `json:"seq,omitempty"`
	CreatedAt time.Time           `json:"created_at"`
	UpdatedAt time.Time           `json:"updated_at"`
}

type RouterPendingUserInput struct {
	RootID          string    `json:"root_id"`
	ScopeKey        string    `json:"scope_key"`
	MessageID       string    `json:"message_id"`
	Source          string    `json:"source,omitempty"`
	Body            string    `json:"body"`
	State           string    `json:"state"`
	AnsweredReplyID string    `json:"answered_reply_id,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

type RouterReplyLedger struct {
	db       *sql.DB
	initOnce sync.Once
	initErr  error
}

func NewRouterReplyLedger(db *sql.DB) *RouterReplyLedger {
	return &RouterReplyLedger{db: db}
}

func (l *RouterReplyLedger) ensureSchema(ctx context.Context) error {
	if l == nil || l.db == nil {
		return errors.New("router reply ledger: store not initialized")
	}
	l.initOnce.Do(func() {
		_, l.initErr = l.db.ExecContext(context.Background(), `
CREATE TABLE IF NOT EXISTS router_reply_ledger (
  root_id TEXT NOT NULL,
  scope_key TEXT NOT NULL,
  reply_id TEXT NOT NULL,
  turn_id TEXT NOT NULL,
  turn_kind TEXT NOT NULL,
  message_id TEXT NOT NULL DEFAULT '',
  reply_to_id TEXT NOT NULL DEFAULT '',
  source TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL DEFAULT '',
  body TEXT NOT NULL DEFAULT '',
  action_key TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL DEFAULT 'recorded',
  seq INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY(root_id, scope_key, reply_id)
);
CREATE INDEX IF NOT EXISTS idx_router_replies_turn
  ON router_reply_ledger(root_id, scope_key, turn_id, turn_kind);
CREATE TABLE IF NOT EXISTS router_pending_user_inputs (
  root_id TEXT NOT NULL,
  scope_key TEXT NOT NULL,
  message_id TEXT NOT NULL,
  source TEXT NOT NULL DEFAULT '',
  body TEXT NOT NULL,
  state TEXT NOT NULL DEFAULT 'pending',
  answered_reply_id TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY(root_id, scope_key, message_id)
);`)
	})
	if l.initErr != nil {
		return fmt.Errorf("router reply ledger: schema: %w", l.initErr)
	}
	return nil
}

// RecordReply 幂等写入一条回复记录。若同一 reply_id 已存在，返回既有记录且
// created=false；同一正文换新 reply_id 会新增一条，不被误去重。
func (l *RouterReplyLedger) RecordReply(ctx context.Context, rec RouterReplyRecord) (RouterReplyRecord, bool, error) {
	if err := l.ensureSchema(ctx); err != nil {
		return RouterReplyRecord{}, false, err
	}
	return recordRouterReply(ctx, l.db, rec)
}

func recordRouterReply(ctx context.Context, db messageQueueExecer, rec RouterReplyRecord) (RouterReplyRecord, bool, error) {
	rec.RootID = strings.TrimSpace(rec.RootID)
	rec.ScopeKey = strings.TrimSpace(rec.ScopeKey)
	rec.ReplyID = strings.TrimSpace(rec.ReplyID)
	if rec.RootID == "" || rec.ScopeKey == "" || rec.ReplyID == "" {
		return RouterReplyRecord{}, false, errors.New("router reply ledger: root_id/scope_key/reply_id required")
	}
	if rec.TurnKind == "" {
		rec.TurnKind = RouterReplyTurnUser
	}
	if rec.State == "" {
		rec.State = RouterReplyStateRecorded
	}
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = time.Now().UTC()
	}
	rec.UpdatedAt = rec.CreatedAt
	res, err := db.ExecContext(ctx, `
INSERT INTO router_reply_ledger (
  root_id, scope_key, reply_id, turn_id, turn_kind, message_id, reply_to_id,
  source, kind, body, action_key, state, seq, created_at, updated_at
) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(root_id, scope_key, reply_id) DO NOTHING`,
		rec.RootID, rec.ScopeKey, rec.ReplyID, rec.TurnID, string(rec.TurnKind),
		rec.MessageID, rec.ReplyToID, rec.Source, rec.Kind, rec.Body, rec.ActionKey,
		rec.State, rec.Seq, formatRouterReplyTime(rec.CreatedAt), formatRouterReplyTime(rec.UpdatedAt))
	if err != nil {
		return RouterReplyRecord{}, false, fmt.Errorf("router reply ledger: insert: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected > 0 {
		return rec, true, nil
	}
	existing, found, err := findRouterReply(ctx, db, rec.RootID, rec.ScopeKey, rec.ReplyID)
	if err != nil {
		return RouterReplyRecord{}, false, err
	}
	if !found {
		return rec, true, nil
	}
	return existing, false, nil
}

func (l *RouterReplyLedger) FindReply(ctx context.Context, rootID, scopeKey, replyID string) (RouterReplyRecord, bool, error) {
	if err := l.ensureSchema(ctx); err != nil {
		return RouterReplyRecord{}, false, err
	}
	return findRouterReply(ctx, l.db, rootID, scopeKey, replyID)
}

func findRouterReply(ctx context.Context, db messageQueueExecer, rootID, scopeKey, replyID string) (RouterReplyRecord, bool, error) {
	row := db.QueryRowContext(ctx, `
SELECT root_id, scope_key, reply_id, turn_id, turn_kind, message_id, reply_to_id,
       source, kind, body, action_key, state, seq, created_at, updated_at
FROM router_reply_ledger
WHERE root_id = ? AND scope_key = ? AND reply_id = ?`,
		strings.TrimSpace(rootID), strings.TrimSpace(scopeKey), strings.TrimSpace(replyID))
	rec, err := scanRouterReplyRecord(row)
	if errors.Is(err, sql.ErrNoRows) {
		return RouterReplyRecord{}, false, nil
	}
	if err != nil {
		return RouterReplyRecord{}, false, err
	}
	return rec, true, nil
}

func (l *RouterReplyLedger) Replies(ctx context.Context, rootID, scopeKey string) ([]RouterReplyRecord, error) {
	if err := l.ensureSchema(ctx); err != nil {
		return nil, err
	}
	rows, err := l.db.QueryContext(ctx, `
SELECT root_id, scope_key, reply_id, turn_id, turn_kind, message_id, reply_to_id,
       source, kind, body, action_key, state, seq, created_at, updated_at
FROM router_reply_ledger
WHERE root_id = ? AND scope_key = ?
ORDER BY created_at ASC, reply_id ASC`,
		strings.TrimSpace(rootID), strings.TrimSpace(scopeKey))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RouterReplyRecord, 0)
	for rows.Next() {
		rec, err := scanRouterReplyRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func scanRouterReplyRecord(row interface{ Scan(...any) error }) (RouterReplyRecord, error) {
	var rec RouterReplyRecord
	var kind, created, updated string
	if err := row.Scan(&rec.RootID, &rec.ScopeKey, &rec.ReplyID, &rec.TurnID, &kind,
		&rec.MessageID, &rec.ReplyToID, &rec.Source, &rec.Kind, &rec.Body,
		&rec.ActionKey, &rec.State, &rec.Seq, &created, &updated); err != nil {
		return RouterReplyRecord{}, err
	}
	rec.TurnKind = RouterReplyTurnKind(kind)
	rec.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	rec.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updated)
	return rec, nil
}

// ProjectReply 把一条回复标记为已投影。同一 reply_id 重复投影返回 false，
// 不产生第二条可见回复；同文的新 reply_id 仍返回 true。
func (l *RouterReplyLedger) ProjectReply(ctx context.Context, rootID, scopeKey, replyID string) (bool, error) {
	if err := l.ensureSchema(ctx); err != nil {
		return false, err
	}
	// 只允许 recorded -> projected，避免已投影回复被重复投影，或把已应用的
	// 业务动作状态回退成 projected。
	res, err := l.db.ExecContext(ctx, `
UPDATE router_reply_ledger SET state = ?, updated_at = ?
WHERE root_id = ? AND scope_key = ? AND reply_id = ? AND state = ?`,
		RouterReplyStateProjected, formatRouterReplyTime(time.Now().UTC()),
		strings.TrimSpace(rootID), strings.TrimSpace(scopeKey), strings.TrimSpace(replyID),
		RouterReplyStateRecorded)
	if err != nil {
		return false, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return affected > 0, nil
}

// MarkReplyApplied 标记动作已经产生业务副作用。重复投递时 Used 可据此避免再次
// 派发已合并/已执行的动作，只补写缺失的答复。
func (l *RouterReplyLedger) MarkReplyApplied(ctx context.Context, rootID, scopeKey, replyID string) (bool, error) {
	if err := l.ensureSchema(ctx); err != nil {
		return false, err
	}
	res, err := l.db.ExecContext(ctx, `
UPDATE router_reply_ledger SET state = ?, updated_at = ?
WHERE root_id = ? AND scope_key = ? AND reply_id = ? AND state <> ?`,
		RouterReplyStateApplied, formatRouterReplyTime(time.Now().UTC()),
		strings.TrimSpace(rootID), strings.TrimSpace(scopeKey), strings.TrimSpace(replyID),
		RouterReplyStateApplied)
	if err != nil {
		return false, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return affected > 0, nil
}

func (l *RouterReplyLedger) ReplyApplied(ctx context.Context, rootID, scopeKey, replyID string) (bool, error) {
	rec, found, err := l.FindReply(ctx, rootID, scopeKey, replyID)
	if err != nil {
		return false, err
	}
	return found && rec.State == RouterReplyStateApplied, nil
}

// RecordPendingUserInput 记录一条等待 Router 答复的用户原文；事件回合不得把它
// 标为 answered。
func (l *RouterReplyLedger) RecordPendingUserInput(ctx context.Context, rootID, scopeKey, messageID, source, body string) error {
	if err := l.ensureSchema(ctx); err != nil {
		return err
	}
	return insertRouterPendingInput(ctx, l.db, rootID, scopeKey, messageID, source, body)
}

func insertRouterPendingInput(ctx context.Context, exec sqlExec, rootID, scopeKey, messageID, source, body string) error {
	rootID = strings.TrimSpace(rootID)
	scopeKey = strings.TrimSpace(scopeKey)
	messageID = strings.TrimSpace(messageID)
	if rootID == "" || scopeKey == "" || messageID == "" {
		return errors.New("router reply ledger: pending input requires root/scope/message id")
	}
	now := formatRouterReplyTime(time.Now().UTC())
	_, err := exec.ExecContext(ctx, `
INSERT INTO router_pending_user_inputs (
  root_id, scope_key, message_id, source, body, state, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, 'pending', ?, ?)
ON CONFLICT(root_id, scope_key, message_id) DO NOTHING`,
		rootID, scopeKey, messageID, strings.TrimSpace(source), body, now, now)
	return err
}

func (l *RouterReplyLedger) MarkPendingUserInputAnswered(ctx context.Context, rootID, scopeKey, messageID, replyID string) (bool, error) {
	if err := l.ensureSchema(ctx); err != nil {
		return false, err
	}
	return markRouterPendingAnswered(ctx, l.db, rootID, scopeKey, messageID, replyID)
}

func markRouterPendingAnswered(ctx context.Context, db sqlExec, rootID, scopeKey, messageID, replyID string) (bool, error) {
	res, err := db.ExecContext(ctx, `
UPDATE router_pending_user_inputs
SET state = 'answered', answered_reply_id = ?, updated_at = ?
WHERE root_id = ? AND scope_key = ? AND message_id = ? AND state = 'pending'`,
		strings.TrimSpace(replyID), formatRouterReplyTime(time.Now().UTC()),
		strings.TrimSpace(rootID), strings.TrimSpace(scopeKey), strings.TrimSpace(messageID))
	if err != nil {
		return false, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return affected > 0, nil
}

func (l *RouterReplyLedger) PendingUserInputs(ctx context.Context, rootID, scopeKey string) ([]RouterPendingUserInput, error) {
	if err := l.ensureSchema(ctx); err != nil {
		return nil, err
	}
	rows, err := l.db.QueryContext(ctx, `
SELECT root_id, scope_key, message_id, source, body, state, answered_reply_id, created_at, updated_at
FROM router_pending_user_inputs
WHERE root_id = ? AND scope_key = ? AND state = 'pending'
ORDER BY created_at ASC, message_id ASC`,
		strings.TrimSpace(rootID), strings.TrimSpace(scopeKey))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RouterPendingUserInput, 0)
	for rows.Next() {
		var rec RouterPendingUserInput
		var created, updated string
		if err := rows.Scan(&rec.RootID, &rec.ScopeKey, &rec.MessageID, &rec.Source, &rec.Body,
			&rec.State, &rec.AnsweredReplyID, &created, &updated); err != nil {
			return nil, err
		}
		rec.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
		rec.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updated)
		out = append(out, rec)
	}
	return out, rows.Err()
}

// RouterReplyIDForAction 用来源消息/回合 + 动作身份生成稳定回复标识。
// 同一次显式发送（同 ReplySeed/TurnID）重复记录得到同一 ID；同文的新回复在
// 新回合/新消息里 seed 不同，得到新 ID。
func RouterReplyIDForAction(scope routerReplyScope, action RouterAction) string {
	actionKey, ok := routerActionIdentityKey(action)
	if !ok {
		raw, _ := json.Marshal(action)
		actionKey = string(raw)
	}
	seed := strings.TrimSpace(scope.ReplyID)
	if seed == "" {
		seed = strings.TrimSpace(scope.MessageID)
	}
	if seed == "" {
		seed = strings.TrimSpace(scope.TurnID)
	}
	material := strings.Join([]string{
		strings.TrimSpace(scope.RootID), strings.TrimSpace(scope.ScopeKey),
		strings.TrimSpace(scope.TurnID), string(scope.TurnKind), seed, actionKey,
	}, "\x00")
	sum := sha256.Sum256([]byte(material))
	return "rpl_" + hex.EncodeToString(sum[:12])
}

// SupplementTimeoutReply 在工具动作已经成功后，只补缺失的用户答复：
// 已有 say/ask_user 时原样返回；否则仅追加一条补答 say，不重复业务动作。
func SupplementTimeoutReply(actions []RouterAction, text string) []RouterAction {
	out := append([]RouterAction(nil), actions...)
	for _, action := range out {
		if action.Kind == RouterActionSay || action.Kind == RouterActionAskUser {
			return out
		}
	}
	text = strings.TrimSpace(text)
	if text == "" {
		text = "已按上一步动作继续处理；本次生成回复超时，先补上必要说明。"
	}
	nextSeq := 0
	for _, action := range out {
		if action.Seq >= nextSeq {
			nextSeq = action.Seq + 1
		}
	}
	return append(out, RouterAction{Seq: nextSeq, Kind: RouterActionSay, Body: text, Purpose: "chat", Synthetic: true})
}

func formatRouterReplyTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}
