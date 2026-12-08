package agentgw

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// approvalDefaultTTL 是新卡的缺省有效期。设计锁定 24h。
const approvalDefaultTTL = 24 * time.Hour

// approvalListDefaultLimit / approvalListMaxLimit 约束 List 分页。
const (
	approvalListDefaultLimit = 50
	approvalListMaxLimit     = 200
)

const approvalTableSchema = `
CREATE TABLE IF NOT EXISTS action_approvals (
	id                TEXT PRIMARY KEY,
	user_id           TEXT NOT NULL DEFAULT '',
	origin_node       TEXT NOT NULL DEFAULT '',
	origin_root_id    TEXT NOT NULL DEFAULT '',
	origin_session    TEXT NOT NULL DEFAULT '',
	origin_task_id    TEXT NOT NULL DEFAULT '',
	caller_role       TEXT NOT NULL DEFAULT '',
	caller_agent      TEXT NOT NULL DEFAULT '',
	reason            TEXT NOT NULL DEFAULT '',
	target_node       TEXT NOT NULL DEFAULT '',
	target_root_id    TEXT NOT NULL DEFAULT '',
	action_kind       TEXT NOT NULL DEFAULT '',
	summary           TEXT NOT NULL DEFAULT '',
	payload_json      TEXT NOT NULL DEFAULT '{}',
	precondition_json TEXT NOT NULL DEFAULT '{}',
	status            TEXT NOT NULL DEFAULT 'pending',
	decision_note     TEXT NOT NULL DEFAULT '',
	decided_by        TEXT NOT NULL DEFAULT '',
	decided_at        TEXT NOT NULL DEFAULT '',
	execution_status  INTEGER NOT NULL DEFAULT 0,
	execution_error   TEXT NOT NULL DEFAULT '',
	executed_at       TEXT NOT NULL DEFAULT '',
	expires_at        TEXT NOT NULL,
	created_at        TEXT NOT NULL,
	updated_at        TEXT NOT NULL
)`
const approvalIndexSchema = `
CREATE INDEX IF NOT EXISTS idx_action_approvals_user_status_updated
	ON action_approvals (user_id, status, updated_at)`
const approvalIndexRootSchema = `
CREATE INDEX IF NOT EXISTS idx_action_approvals_root
	ON action_approvals (origin_root_id, updated_at)`

// ApprovalStore 是 per-account 审批账本：一个账户一个 SQLite 文件、一个实例。
// 与 AGENTS.md #4 一致——共享数据必须走同一实例，不是同一文件两份实例。
type ApprovalStore struct {
	db     *sql.DB
	path   string
	userID string
	now    func() time.Time
	router *Router

	// waiters 唤醒 Wait 阻塞的调用方（Decide/Cancel/惰性过期/执行落终态时 close）。
	waitersSync sync.Mutex
	waiters     map[string]chan struct{}
}

// OpenApprovalStore 打开/创建 <metaDir>/action_approvals.db（WAL）。
// metaDir 由调用方从 fs.RootInfo.EnsureMetaDir() 取，本包不解析账户路径。
func OpenApprovalStore(metaDir string) (*ApprovalStore, error) {
	metaDir = strings.TrimSpace(metaDir)
	if metaDir == "" {
		return nil, errors.New("agentgw: approval store needs a meta dir")
	}
	if err := os.MkdirAll(metaDir, 0o755); err != nil {
		return nil, err
	}
	dbFile := filepath.Join(metaDir, "action_approvals.db")
	db, err := sql.Open("sqlite", dbFile)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)
	if _, err := db.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		db.Close()
		return nil, err
	}
	if _, err := db.Exec(`PRAGMA busy_timeout=5000`); err != nil {
		db.Close()
		return nil, err
	}
	for _, schema := range []string{approvalTableSchema, approvalIndexSchema, approvalIndexRootSchema} {
		if _, err := db.Exec(schema); err != nil {
			db.Close()
			return nil, err
		}
	}
	return &ApprovalStore{
		db:      db,
		path:    dbFile,
		now:     func() time.Time { return time.Now().UTC() },
		waiters: map[string]chan struct{}{},
	}, nil
}

// UserID 返回账本所属账户 id。空表示「未绑定账户」（单账户/测试场景）。
func (s *ApprovalStore) UserID() string {
	if s == nil {
		return ""
	}
	return s.userID
}

// SetRouter 装配跨节点执行器（装配期一次；nil 时执行期返回 ErrApprovalStoreNotReady）。
func (s *ApprovalStore) SetRouter(r *Router) {
	if s != nil {
		s.router = r
	}
}

// SetUserID 绑定账本所属账户 id（装配期一次）。Create 未显式指定 UserID 时回落到它。
func (s *ApprovalStore) SetUserID(uid string) {
	if s != nil {
		s.userID = strings.TrimSpace(uid)
	}
}

// Close 关闭底层数据库。
func (s *ApprovalStore) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *ApprovalStore) clock() time.Time {
	if s == nil || s.now == nil {
		return time.Now().UTC()
	}
	return s.now()
}

// Create 落一行 pending 并返回 id（"appr_"+12 字节随机 hex）。
// 同时按 TTL 过期本账户的 pending 行（惰性清理，无后台 goroutine）。
func (s *ApprovalStore) Create(ctx context.Context, in ApprovalRequest) (Approval, error) {
	if s == nil || s.db == nil {
		return Approval{}, ErrApprovalStoreNotReady
	}
	ttl := in.TTL
	if ttl == 0 {
		ttl = approvalDefaultTTL
	}
	if ttl < 0 {
		return Approval{}, fmt.Errorf("agentgw: approval ttl must be positive")
	}
	userID := in.UserID
	if userID == "" {
		userID = s.userID
	}
	now := s.clock()
	// 惰性清理：把本账户已超时的 pending 行置 expired。失败不阻断新建。
	expiredIDs, _ := s.expirePending(ctx, userID, now)

	target := strings.TrimSpace(in.TargetNode)
	if target == "" {
		target = strings.TrimSpace(in.OriginNode)
	}
	id, err := newApprovalID()
	if err != nil {
		return Approval{}, err
	}
	payload := marshalMap(in.Payload)
	precondition := marshalMap(in.Precondition)
	expires := now.Add(ttl)
	_, err = s.db.ExecContext(ctx, `INSERT INTO action_approvals
		(id, user_id, origin_node, origin_root_id, origin_session, origin_task_id,
		 caller_role, caller_agent, reason, target_node, target_root_id, action_kind, summary,
		 payload_json, precondition_json, status, expires_at, created_at, updated_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		id, userID, in.OriginNode, in.OriginRootID, in.OriginSession, in.OriginTaskID,
		in.CallerRole, in.CallerAgent, in.Reason, target, in.TargetRootID, in.ActionKind, in.Summary,
		payload, precondition, string(ApprovalPending), fmtTime(expires), fmtTime(now), fmtTime(now))
	if err != nil {
		return Approval{}, err
	}
	for _, eid := range expiredIDs {
		s.publish(eid)
	}
	return s.Get(ctx, userID, id)
}

// expirePending 把本账户 now > expires_at 的 pending 行置 expired，返回被过期的 id。
func (s *ApprovalStore) expirePending(ctx context.Context, userID string, now time.Time) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id FROM action_approvals WHERE user_id = ? AND status = ? AND expires_at <= ?`,
		userID, string(ApprovalPending), fmtTime(now))
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, id := range ids {
		if _, err := s.db.ExecContext(ctx,
			`UPDATE action_approvals SET status = ?, updated_at = ? WHERE id = ? AND status = ?`,
			string(ApprovalExpired), fmtTime(now), id, string(ApprovalPending)); err != nil {
			return ids, err
		}
	}
	return ids, nil
}

// List 只读；先做本账户惰性过期再返回。过滤 root/status/after(updated_at 水位)。
func (s *ApprovalStore) List(ctx context.Context, opts ApprovalListOptions) ([]Approval, error) {
	if s == nil || s.db == nil {
		return nil, ErrApprovalStoreNotReady
	}
	now := s.clock()
	expiredIDs, _ := s.expirePending(ctx, opts.UserID, now)

	limit := opts.Limit
	if limit <= 0 {
		limit = approvalListDefaultLimit
	}
	if limit > approvalListMaxLimit {
		limit = approvalListMaxLimit
	}
	var sb strings.Builder
	sb.WriteString(`SELECT ` + approvalColumns + ` FROM action_approvals WHERE user_id = ?`)
	args := []any{opts.UserID}
	if strings.TrimSpace(opts.RootID) != "" {
		sb.WriteString(` AND origin_root_id = ?`)
		args = append(args, opts.RootID)
	}
	if strings.TrimSpace(string(opts.Status)) != "" {
		sb.WriteString(` AND status = ?`)
		args = append(args, string(opts.Status))
	}
	if strings.TrimSpace(opts.After) != "" {
		sb.WriteString(` AND updated_at > ?`)
		args = append(args, opts.After)
	}
	sb.WriteString(` ORDER BY updated_at ASC LIMIT ?`)
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, sb.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Approval
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	for _, eid := range expiredIDs {
		s.publish(eid)
	}
	return out, rows.Err()
}

// Get 只读；先做惰性过期再返回；未找到（或不属于该账户）→ ErrApprovalNotFound。
func (s *ApprovalStore) Get(ctx context.Context, userID, id string) (Approval, error) {
	if s == nil || s.db == nil {
		return Approval{}, ErrApprovalStoreNotReady
	}
	a, err := s.load(ctx, userID, id)
	if err != nil {
		return Approval{}, err
	}
	if a.Status == ApprovalPending && !s.clock().Before(a.ExpiresAt) {
		if _, err := s.db.ExecContext(ctx,
			`UPDATE action_approvals SET status = ?, updated_at = ? WHERE id = ? AND status = ?`,
			string(ApprovalExpired), fmtTime(s.clock()), a.ID, string(ApprovalPending)); err == nil {
			s.publish(a.ID)
			a.Status = ApprovalExpired
			a.UpdatedAt = s.clock()
		}
	}
	return a, nil
}

func (s *ApprovalStore) load(ctx context.Context, userID, id string) (Approval, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+approvalColumns+` FROM action_approvals WHERE id = ? AND user_id = ?`, id, userID)
	a, err := scanApproval(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Approval{}, ErrApprovalNotFound
	}
	return a, err
}

// Decide 是唯一的状态迁移入口（CAS 单事务）：
//
//	approve=true : pending → approved（写 decided_by/decided_at）
//	approve=false: pending → rejected
//
// 非 pending → ErrApprovalAlreadyDecided；now > expires_at → ErrApprovalExpired。
// decide 本身不执行动作；执行由 ExecuteApproved 负责。
func (s *ApprovalStore) Decide(ctx context.Context, userID, id string, approve bool, note, decidedBy string) (Approval, error) {
	if s == nil || s.db == nil {
		return Approval{}, ErrApprovalStoreNotReady
	}
	now := s.clock()
	a, err := s.load(ctx, userID, id)
	if err != nil {
		return Approval{}, err
	}
	if a.Status != ApprovalPending {
		return a, ErrApprovalAlreadyDecided
	}
	if !now.Before(a.ExpiresAt) {
		if _, uerr := s.db.ExecContext(ctx,
			`UPDATE action_approvals SET status = ?, updated_at = ? WHERE id = ? AND status = ?`,
			string(ApprovalExpired), fmtTime(now), a.ID, string(ApprovalPending)); uerr == nil {
			s.publish(a.ID)
		}
		a.Status = ApprovalExpired
		return a, ErrApprovalExpired
	}
	next := ApprovalApproved
	if !approve {
		next = ApprovalRejected
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE action_approvals SET status = ?, decision_note = ?, decided_by = ?, decided_at = ?, updated_at = ?
		 WHERE id = ? AND user_id = ? AND status = ?`,
		string(next), note, decidedBy, fmtTime(now), fmtTime(now), a.ID, userID, string(ApprovalPending))
	if err != nil {
		return Approval{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// 并发：别人先迁移了。
		return s.load(ctx, userID, id)
	}
	s.publish(a.ID)
	return s.load(ctx, userID, id)
}

// Cancel 让发起者撤回：仅 pending → cancelled。
func (s *ApprovalStore) Cancel(ctx context.Context, userID, id string) (Approval, error) {
	if s == nil || s.db == nil {
		return Approval{}, ErrApprovalStoreNotReady
	}
	now := s.clock()
	a, err := s.load(ctx, userID, id)
	if err != nil {
		return Approval{}, err
	}
	if a.Status != ApprovalPending {
		return a, ErrApprovalAlreadyDecided
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE action_approvals SET status = ?, updated_at = ? WHERE id = ? AND user_id = ? AND status = ?`,
		string(ApprovalCancelled), fmtTime(now), a.ID, userID, string(ApprovalPending))
	if err != nil {
		return Approval{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return s.load(ctx, userID, id)
	}
	s.publish(a.ID)
	return s.load(ctx, userID, id)
}

// Wait 是 CLI 长轮询：阻塞直到该行离开 pending/approved 或 ctx 到期。
// 返回最终行；超时且未终态时返回当前行与 ErrApprovalWaitTimeout。
func (s *ApprovalStore) Wait(ctx context.Context, userID, id string) (Approval, error) {
	if s == nil || s.db == nil {
		return Approval{}, ErrApprovalStoreNotReady
	}
	if _, err := s.load(ctx, userID, id); err != nil {
		return Approval{}, err
	}
	ch := s.waiter(id)
	defer s.dropWaiter(id, ch)

	for {
		a, err := s.Get(ctx, userID, id)
		if err != nil {
			return Approval{}, err
		}
		if isTerminal(a.Status) {
			return a, nil
		}
		select {
		case <-ctx.Done():
			cur, gerr := s.Get(context.Background(), userID, id)
			if gerr != nil {
				return a, ErrApprovalWaitTimeout
			}
			return cur, ErrApprovalWaitTimeout
		case <-ch:
			// 有人迁移了；重新读。
		}
	}
}

func (s *ApprovalStore) waiter(id string) chan struct{} {
	s.waitersSync.Lock()
	defer s.waitersSync.Unlock()
	if s.waiters == nil {
		s.waiters = map[string]chan struct{}{}
	}
	ch, ok := s.waiters[id]
	if !ok {
		ch = make(chan struct{})
		s.waiters[id] = ch
	}
	return ch
}

func (s *ApprovalStore) dropWaiter(id string, ch chan struct{}) {
	s.waitersSync.Lock()
	defer s.waitersSync.Unlock()
	if cur, ok := s.waiters[id]; ok && cur == ch {
		delete(s.waiters, id)
	}
}

// publish 唤醒所有阻塞在该 id 上的 Wait。DB 行本身已迁移，close 只负责通知。
func (s *ApprovalStore) publish(id string) {
	s.waitersSync.Lock()
	defer s.waitersSync.Unlock()
	if ch, ok := s.waiters[id]; ok {
		close(ch)
		delete(s.waiters, id)
	}
}

func isTerminal(st ApprovalStatus) bool {
	switch st {
	case ApprovalExecuted, ApprovalRejected, ApprovalCancelled, ApprovalExpired, ApprovalFailed:
		return true
	default:
		return false
	}
}

const approvalColumns = `id, user_id, origin_node, origin_root_id, origin_session, origin_task_id,
	caller_role, caller_agent, reason, target_node, target_root_id, action_kind, summary,
	payload_json, precondition_json, status, decision_note, decided_by, decided_at,
	execution_status, execution_error, executed_at, expires_at, created_at, updated_at`

type scanner interface {
	Scan(dest ...any) error
}

func scanApproval(r scanner) (Approval, error) {
	var (
		a                                  Approval
		payload, precondition              string
		decidedAt, executedAt              string
		expiresAt, createdAt, updatedAtStr string
		status                             string
	)
	if err := r.Scan(
		&a.ID, &a.UserID, &a.OriginNode, &a.OriginRootID, &a.OriginSession, &a.OriginTaskID,
		&a.CallerRole, &a.CallerAgent, &a.Reason, &a.TargetNode, &a.TargetRootID, &a.ActionKind, &a.Summary,
		&payload, &precondition, &status, &a.DecisionNote, &a.DecidedBy, &decidedAt,
		&a.ExecutionStatus, &a.ExecutionError, &executedAt, &expiresAt, &createdAt, &updatedAtStr,
	); err != nil {
		return Approval{}, err
	}
	a.Status = ApprovalStatus(status)
	a.Payload = unmarshalMap(payload)
	a.Precondition = unmarshalMap(precondition)
	a.DecidedAt = parseTimePtr(decidedAt)
	a.ExecutedAt = parseTimePtr(executedAt)
	a.ExpiresAt = parseTime(expiresAt)
	a.CreatedAt = parseTime(createdAt)
	a.UpdatedAt = parseTime(updatedAtStr)
	return a, nil
}

func newApprovalID() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "appr_" + hex.EncodeToString(b[:]), nil
}

func marshalMap(m map[string]any) string {
	if len(m) == 0 {
		return "{}"
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func unmarshalMap(raw string) map[string]any {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "{}" {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil
	}
	if len(m) == 0 {
		return nil
	}
	return m
}

func fmtTime(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func parseTime(raw string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, raw)
	return t
}

func parseTimePtr(raw string) *time.Time {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return nil
	}
	return &t
}
