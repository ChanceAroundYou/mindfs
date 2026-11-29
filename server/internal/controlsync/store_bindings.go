package controlsync

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// ErrBindingNotFound 表示这个账户还没有任何 controller 绑定记录。
// 导出是为了让读端把「从未绑定」与「库坏了」分开。
var ErrBindingNotFound = errors.New("controlsync: controller binding not found")

// ErrBindingStaleGeneration 拦住复制域把旧快照覆盖到新绑定上。
var ErrBindingStaleGeneration = errors.New("controlsync: binding generation regression")

// ErrBindingLeaseActive 拦住墓碑删除一条仍在租约内的绑定。
var ErrBindingLeaseActive = errors.New("controlsync: binding lease still active")

// ErrControllerConflict 是账户被别的 controller 占住时的唯一哨兵。
// 具体占位记录用 BindingConflictError 带着，API 据此回 409 + binding。
var ErrControllerConflict = errors.New("controlsync: controller_conflict")

// BindingConflictError 把一个冲突和「当前谁持有这个账户」绑在一起。
// 只回一句「冲突了」会逼调用方再去查一遍，而此刻它需要的正是那台机器。
type BindingConflictError struct {
	Binding Binding
}

func (e BindingConflictError) Error() string {
	return fmt.Sprintf("%s: account %q is bound to controller %q (instance %q), generation %d",
		ErrControllerConflict, e.Binding.AccountID, e.Binding.ControllerID,
		e.Binding.ControllerInstanceID, e.Binding.Generation)
}

func (e BindingConflictError) Unwrap() error { return ErrControllerConflict }

// ClaimRequest 是一次 claim 的输入。controller_id 是稳定身份，controller_instance_id
// 是这一次安装/进程的实例身份；两者任一相同都认作「还是同一个 controller」。
type ClaimRequest struct {
	AccountID            string `json:"account_id"`
	ControllerID         string `json:"controller_id"`
	ControllerInstanceID string `json:"controller_instance_id"`
	Generation           int64  `json:"generation"`
	LeaseTTLSeconds      int64  `json:"lease_ttl_seconds,omitempty"`
	Takeover             bool   `json:"takeover"`
	// LeaseTTL 给进程内调用方覆盖租约长度（JSON 里用 LeaseTTLSeconds）。
	LeaseTTL time.Duration `json:"-"`
}

// MaxBindingGeneration 留出一位余量给交接的 +1，避免 int64 溢出后回绕成 0。
const MaxBindingGeneration = int64(math.MaxInt64 - 1)

// MaxBindingLeaseTTL 防止 LeaseTTLSeconds 转成 time.Duration 时溢出，
// 也防止一次误配把租约签到一个不可预期的年份。
const MaxBindingLeaseTTL = 30 * 24 * time.Hour

// DefaultBindingLeaseTTL 是没有显式指定租约时的默认长度。
// 租约只是存活提示，不是正确性依据 —— 真正裁决脑裂的是 generation + 显式 takeover。
const DefaultBindingLeaseTTL = 24 * time.Hour

func (r ClaimRequest) ttl() time.Duration {
	if r.LeaseTTL > 0 {
		return r.LeaseTTL
	}
	if r.LeaseTTLSeconds > 0 {
		return time.Duration(r.LeaseTTLSeconds) * time.Second
	}
	return DefaultBindingLeaseTTL
}

// Validate 拦住会写出 unusable 记录的请求（API 400）。
func (r ClaimRequest) Validate() error {
	if !accountKeyPattern.MatchString(strings.TrimSpace(r.AccountID)) {
		return fmt.Errorf("controlsync: invalid account id %q", r.AccountID)
	}
	if strings.TrimSpace(r.ControllerID) == "" {
		return errors.New("controlsync: controller_id required")
	}
	if strings.TrimSpace(r.ControllerInstanceID) == "" {
		return errors.New("controlsync: controller_instance_id required")
	}
	if r.Generation < 0 || r.Generation >= MaxBindingGeneration {
		return fmt.Errorf("controlsync: generation out of range: %d", r.Generation)
	}
	if r.LeaseTTL < 0 || r.LeaseTTL > MaxBindingLeaseTTL {
		return errors.New("controlsync: lease_ttl out of range")
	}
	if r.LeaseTTLSeconds < 0 || r.LeaseTTLSeconds > int64(MaxBindingLeaseTTL/time.Second) {
		return errors.New("controlsync: lease_ttl_seconds out of range")
	}
	return nil
}

// Binding 是一个账户当前的 controller 归属。复制域的载荷就是它的 JSON。
//
// 载荷里没有任何 token / 口令：绑定只回答「谁管这个账户」，不携带凭据。
type Binding struct {
	AccountID            string    `json:"account_id"`
	ControllerID         string    `json:"controller_id"`
	ControllerInstanceID string    `json:"controller_instance_id"`
	Generation           int64     `json:"generation"`
	LeaseExpiresAt       time.Time `json:"lease_expires_at"`
	PreviousController   string    `json:"previous_controller,omitempty"`
	UpdatedAt            time.Time `json:"updated_at"`
}

// bindingStore 是复制域需要的能力面。Claim 与 Upsert 刻意分开：
// 同步应用远端记录必须原样落地，不能走本地的冲突裁决。
type bindingStore interface {
	ListBindings(ctx context.Context) ([]Binding, error)
	UpsertBinding(ctx context.Context, binding Binding) error
	DeleteBinding(ctx context.Context, accountID string) error
}

// SetClock 注入时间源。测试可以钉死 now，生产由 Open 默认设为 time.Now。
// nil 表示恢复默认。
func (s *Store) SetClock(now func() time.Time) {
	if s == nil {
		return
	}
	if now == nil {
		now = time.Now
	}
	s.now = now
}

func (s *Store) clock() func() time.Time {
	now := s.now
	if now == nil {
		now = time.Now
	}
	return now
}

// GetBinding 读一个账户的绑定；没有记录返回 ErrBindingNotFound。
func (s *Store) GetBinding(ctx context.Context, accountID string) (Binding, error) {
	if s == nil || s.db == nil {
		return Binding{}, errors.New("controlsync: store closed")
	}
	accountID = strings.TrimSpace(accountID)
	if !accountKeyPattern.MatchString(accountID) {
		return Binding{}, fmt.Errorf("controlsync: invalid account id %q", accountID)
	}
	var b Binding
	var controllerID, instanceID, previous, lease, updated string
	err := s.db.QueryRowContext(ctx, `
SELECT account_id, controller_id, controller_instance_id, generation, lease_expires_at, previous_controller, updated_at
FROM controller_bindings WHERE account_id = ?`, accountID).Scan(
		&b.AccountID, &controllerID, &instanceID, &b.Generation, &lease, &previous, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return Binding{}, fmt.Errorf("%w: %s", ErrBindingNotFound, accountID)
	}
	if err != nil {
		return Binding{}, fmt.Errorf("controlsync: get binding: %w", err)
	}
	b.ControllerID, b.ControllerInstanceID, b.PreviousController = controllerID, instanceID, previous
	if b.LeaseExpiresAt, err = parseBindingTime(lease); err != nil {
		return Binding{}, fmt.Errorf("controlsync: binding lease %s: %w", accountID, err)
	}
	if b.UpdatedAt, err = parseBindingTime(updated); err != nil {
		return Binding{}, fmt.Errorf("controlsync: binding updated_at %s: %w", accountID, err)
	}
	return b, nil
}

// ListBindings 按 account_id 排序，给 API 与 Snapshot 一个稳定顺序。
func (s *Store) ListBindings(ctx context.Context) ([]Binding, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("controlsync: store closed")
	}
	return listBindings(ctx, s.db)
}

func listBindings(ctx context.Context, q recordQuerier) ([]Binding, error) {
	rows, err := q.QueryContext(ctx, `
SELECT account_id, controller_id, controller_instance_id, generation, lease_expires_at, previous_controller, updated_at
FROM controller_bindings ORDER BY account_id ASC`)
	if err != nil {
		return nil, fmt.Errorf("controlsync: list bindings: %w", err)
	}
	defer rows.Close()
	out := []Binding{}
	for rows.Next() {
		var b Binding
		var controllerID, instanceID, previous, lease, updated string
		if err := rows.Scan(&b.AccountID, &controllerID, &instanceID, &b.Generation,
			&lease, &previous, &updated); err != nil {
			return nil, fmt.Errorf("controlsync: scan binding: %w", err)
		}
		b.ControllerID, b.ControllerInstanceID, b.PreviousController = controllerID, instanceID, previous
		if b.LeaseExpiresAt, err = parseBindingTime(lease); err != nil {
			return nil, fmt.Errorf("controlsync: binding lease %s: %w", b.AccountID, err)
		}
		if b.UpdatedAt, err = parseBindingTime(updated); err != nil {
			return nil, fmt.Errorf("controlsync: binding updated_at %s: %w", b.AccountID, err)
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// BindingBatchError 带回整批 claim 里所有冲突账户；调用方据此让本机停服，
// 而不是只记一条日志继续以 controller 身份服务。
type BindingBatchError struct {
	Err       error
	Conflicts []Binding
}

func (e BindingBatchError) Error() string { return e.Err.Error() }
func (e BindingBatchError) Unwrap() error { return e.Err }

type claimQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

// ClaimBinding 在单个事务里裁决并写入一个账户的归属。
//
// 身份只认 controller_instance_id；controller_id 相同但 instance 不同属于冒用。
func (s *Store) ClaimBinding(ctx context.Context, req ClaimRequest) (Binding, error) {
	if s == nil || s.db == nil {
		return Binding{}, errors.New("controlsync: store closed")
	}
	if err := req.Validate(); err != nil {
		return Binding{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Binding{}, fmt.Errorf("controlsync: claim begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	_, out, err := s.claimInTx(ctx, tx, req, s.clock()().UTC())
	if err != nil {
		return Binding{}, err
	}
	if err = tx.Commit(); err != nil {
		return Binding{}, fmt.Errorf("controlsync: claim commit: %w", err)
	}
	return out, nil
}

// ClaimBindings 把一批账户的 claim 放进同一个事务：先逐条预检，任何一条冲突
// 都不留下部分写入。启动批量 claim 与配对 claim 必须走这里。
func (s *Store) ClaimBindings(ctx context.Context, reqs []ClaimRequest) ([]Binding, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("controlsync: store closed")
	}
	if len(reqs) == 0 {
		return nil, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("controlsync: batch claim begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	now := s.clock()().UTC()
	out := make([]Binding, 0, len(reqs))
	var conflicts []Binding
	for _, req := range reqs {
		current, binding, err := s.claimInTx(ctx, tx, req, now)
		if err != nil {
			if errors.Is(err, ErrControllerConflict) && current.AccountID != "" {
				conflicts = append(conflicts, current)
				continue
			}
			return nil, err
		}
		out = append(out, binding)
	}
	if len(conflicts) > 0 {
		return nil, BindingBatchError{Err: ErrControllerConflict, Conflicts: conflicts}
	}
	if err = tx.Commit(); err != nil {
		return nil, fmt.Errorf("controlsync: batch claim commit: %w", err)
	}
	return out, nil
}

// claimInTx 返回（当前占位记录、写入结果、错误）。冲突时当前记录用于上报停服状态。
func (s *Store) claimInTx(ctx context.Context, q claimQuerier, req ClaimRequest, now time.Time) (Binding, Binding, error) {
	if err := req.Validate(); err != nil {
		return Binding{}, Binding{}, err
	}
	req.AccountID = strings.TrimSpace(req.AccountID)
	req.ControllerID = strings.TrimSpace(req.ControllerID)
	req.ControllerInstanceID = strings.TrimSpace(req.ControllerInstanceID)
	leaseUntil := now.Add(req.ttl()).UTC()

	var current Binding
	var controllerID, instanceID, previous, lease, updated string
	err := q.QueryRowContext(ctx, `
SELECT account_id, controller_id, controller_instance_id, generation, lease_expires_at, previous_controller, updated_at
FROM controller_bindings WHERE account_id = ?`, req.AccountID).Scan(
		&current.AccountID, &controllerID, &instanceID, &current.Generation, &lease, &previous, &updated)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		current = Binding{}
	case err != nil:
		return Binding{}, Binding{}, fmt.Errorf("controlsync: claim read: %w", err)
	default:
		current.ControllerID, current.ControllerInstanceID, current.PreviousController = controllerID, instanceID, previous
		if current.LeaseExpiresAt, err = parseBindingTime(lease); err != nil {
			return Binding{}, Binding{}, fmt.Errorf("controlsync: claim lease: %w", err)
		}
		if current.UpdatedAt, err = parseBindingTime(updated); err != nil {
			return Binding{}, Binding{}, fmt.Errorf("controlsync: claim updated_at: %w", err)
		}
	}
	if current.Generation >= MaxBindingGeneration {
		return current, Binding{}, fmt.Errorf("controlsync: stored generation out of range: %d", current.Generation)
	}

	var out Binding
	switch {
	case current.AccountID == "":
		out = newBinding(req, maxBindingGeneration(1, req.Generation), leaseUntil, now, "")
	case sameController(current, req):
		out = newBinding(req, maxBindingGeneration(current.Generation, req.Generation), leaseUntil, now, current.PreviousController)
	case !req.Takeover:
		return current, Binding{}, BindingConflictError{Binding: current}
	case now.Before(current.LeaseExpiresAt):
		// 旧租约还有效：显式接管也不能越过还活着的 controller。
		return current, Binding{}, BindingConflictError{Binding: current}
	default:
		out = newBinding(req, maxBindingGeneration(current.Generation, req.Generation)+1,
			leaseUntil, now, current.ControllerID)
	}
	if out.Generation >= MaxBindingGeneration {
		return current, Binding{}, fmt.Errorf("controlsync: generation overflow after claim")
	}

	if _, err := q.ExecContext(ctx, `
INSERT INTO controller_bindings(account_id, controller_id, controller_instance_id, generation, lease_expires_at, previous_controller, updated_at)
VALUES(?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(account_id) DO UPDATE SET
	controller_id = excluded.controller_id,
	controller_instance_id = excluded.controller_instance_id,
	generation = excluded.generation,
	lease_expires_at = excluded.lease_expires_at,
	previous_controller = excluded.previous_controller,
	updated_at = excluded.updated_at`,
		out.AccountID, out.ControllerID, out.ControllerInstanceID, out.Generation,
		formatBindingTime(out.LeaseExpiresAt), out.PreviousController,
		formatBindingTime(out.UpdatedAt)); err != nil {
		return current, Binding{}, fmt.Errorf("controlsync: claim write: %w", err)
	}
	return current, out, nil
}

// UpsertBinding 原样落地一条远端绑定记录，不跑冲突裁决。
// 只有 controller_binding 复制域的 Apply 能调用它；本地 claim 必须走 ClaimBinding。
func (s *Store) UpsertBinding(ctx context.Context, b Binding) error {
	if s == nil || s.db == nil {
		return errors.New("controlsync: store closed")
	}
	b.AccountID = strings.TrimSpace(b.AccountID)
	if !accountKeyPattern.MatchString(b.AccountID) {
		return fmt.Errorf("controlsync: invalid account id %q", b.AccountID)
	}
	if strings.TrimSpace(b.ControllerID) == "" {
		return errors.New("controlsync: controller_id required")
	}
	b.ControllerID = strings.TrimSpace(b.ControllerID)
	b.ControllerInstanceID = strings.TrimSpace(b.ControllerInstanceID)
	b.PreviousController = strings.TrimSpace(b.PreviousController)
	if b.Generation < 1 {
		b.Generation = 1
	}
	if b.UpdatedAt.IsZero() {
		b.UpdatedAt = s.clock()()
	}
	b.LeaseExpiresAt = b.LeaseExpiresAt.UTC()
	b.UpdatedAt = b.UpdatedAt.UTC()
	if b.Generation >= MaxBindingGeneration {
		return fmt.Errorf("controlsync: binding generation out of range: %d", b.Generation)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("controlsync: upsert begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	current, err := scanBindingRow(tx.QueryRowContext(ctx,
		`SELECT account_id, controller_id, controller_instance_id, generation, lease_expires_at, previous_controller, updated_at FROM controller_bindings WHERE account_id = ?`, b.AccountID))
	if err != nil && !errors.Is(err, ErrBindingNotFound) {
		return err
	}
	if err == nil {
		if b.Generation < current.Generation {
			return fmt.Errorf("%w: account=%s incoming=%d current=%d", ErrBindingStaleGeneration, b.AccountID, b.Generation, current.Generation)
		}
		if b.Generation == current.Generation && b.ControllerInstanceID != current.ControllerInstanceID &&
			s.clock()().UTC().Before(current.LeaseExpiresAt) {
			return fmt.Errorf("%w: account=%s owner=%s", ErrControllerConflict, b.AccountID, current.ControllerInstanceID)
		}
	}
	if _, err = tx.ExecContext(ctx, `
INSERT INTO controller_bindings(account_id, controller_id, controller_instance_id, generation, lease_expires_at, previous_controller, updated_at)
VALUES(?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(account_id) DO UPDATE SET
	controller_id = excluded.controller_id,
	controller_instance_id = excluded.controller_instance_id,
	generation = excluded.generation,
	lease_expires_at = excluded.lease_expires_at,
	previous_controller = excluded.previous_controller,
	updated_at = excluded.updated_at`,
		b.AccountID, b.ControllerID, b.ControllerInstanceID, b.Generation,
		formatBindingTime(b.LeaseExpiresAt), b.PreviousController,
		formatBindingTime(b.UpdatedAt)); err != nil {
		return fmt.Errorf("controlsync: upsert binding: %w", err)
	}
	return tx.Commit()
}

// DeleteBinding 处理墓碑。绑定没有本地 API 删除入口，只有复制域能调用。
func (s *Store) DeleteBinding(ctx context.Context, accountID string) error {
	if s == nil || s.db == nil {
		return errors.New("controlsync: store closed")
	}
	accountID = strings.TrimSpace(accountID)
	if !accountKeyPattern.MatchString(accountID) {
		return fmt.Errorf("controlsync: invalid account id %q", accountID)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("controlsync: delete begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	current, err := scanBindingRow(tx.QueryRowContext(ctx,
		`SELECT account_id, controller_id, controller_instance_id, generation, lease_expires_at, previous_controller, updated_at FROM controller_bindings WHERE account_id = ?`, accountID))
	if errors.Is(err, ErrBindingNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	// 租约还在就不接受墓碑：远端 replica 落后一拍不能把主控的活绑定删掉。
	if s.clock()().UTC().Before(current.LeaseExpiresAt) {
		return fmt.Errorf("%w: account=%s until=%s", ErrBindingLeaseActive, accountID, formatBindingTime(current.LeaseExpiresAt))
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM controller_bindings WHERE account_id = ?`, accountID); err != nil {
		return fmt.Errorf("controlsync: delete binding: %w", err)
	}
	return tx.Commit()
}

// sameController 只认 controller_instance_id：controller_id 是展示用的稳定名，
// 谁都能在请求里填成别人的名字。同 id 不同 instance 属于冒用，必须按冲突处理。
func sameController(b Binding, req ClaimRequest) bool {
	return strings.TrimSpace(req.ControllerInstanceID) != "" &&
		b.ControllerInstanceID == strings.TrimSpace(req.ControllerInstanceID)
}

func newBinding(req ClaimRequest, generation int64, leaseUntil, now time.Time, previous string) Binding {
	return Binding{
		AccountID:            req.AccountID,
		ControllerID:         req.ControllerID,
		ControllerInstanceID: req.ControllerInstanceID,
		Generation:           generation,
		LeaseExpiresAt:       leaseUntil,
		PreviousController:   previous,
		UpdatedAt:            now,
	}
}

func maxBindingGeneration(a, b int64) int64 {
	if a > b {
		return a
	}
	if b > 0 {
		return b
	}
	return 1
}

func formatBindingTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func parseBindingTime(raw string) (time.Time, error) {
	if strings.TrimSpace(raw) == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, err
	}
	return t.UTC(), nil
}

// sortedBindings 让域的 Snapshot 与 API 的列表都用同一套稳定顺序。
func sortedBindings(bindings []Binding) []Binding {
	out := append([]Binding(nil), bindings...)
	sort.Slice(out, func(i, j int) bool { return out[i].AccountID < out[j].AccountID })
	return out
}
