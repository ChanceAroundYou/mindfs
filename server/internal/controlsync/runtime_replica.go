package controlsync

import (
	"context"
	"errors"
	"time"
)

// Handover 把副本整体写进权威存储，让页面在离线时看到的是主节点最后给的那一版。
//
// 已经攒了 pending 的 key 跳过：副本那一版已经被本地改动取代，写进去等于拿旧值
// 盖掉用户的编辑。apply 包在 Suppress 里，否则采集会把这次「写入」当成本地改动
// 再回传一遍；Suppress 成功后同时采纳基线，随后的采集不会把副本值重发一遍。
//
// 边界：交接前几毫秒内发生、且还没被采集到的本地写入会被副本值盖掉。这类写入只可能
// 来自非 HTTP 的直写（HTTP 写入在响应前就采集完了），且窗口只有一次 tick 的间隔；
// 宁可留这个已知缺口，也不引入「扫描前后两份全量快照做对账」的复杂度。
func (r *Runtime) Handover(ctx context.Context) error {
	if r == nil || r.cfg.Role != RoleEdge {
		return nil
	}
	var errs error
	for _, domain := range r.registry.Names() {
		if err := r.applyReplicaDomain(ctx, domain); err != nil {
			errs = errors.Join(errs, err)
		}
	}
	// 基线跟着副本走：下一次离线改动算出来的 base_hash 才是真正的共同祖先
	// （副本里的值 = 主节点最后给的值），而不是本地过期的那一版。
	if err := r.capturer.RefreshBaseline(ctx); err != nil {
		errs = errors.Join(errs, err)
	}
	return errs
}

// settle 把待回传推上去，并按结果决定停在哪个模式。
//
// 顺序是固定的，三条都不能换：
//  1. 先算冻结域（有未裁决冲突的域），交给推送方跳过 —— 否则冲突记录的 pending
//     会被推上去并拿到回执删掉，用户还没裁决的改动凭空消失。
//  2. 再推。冻结域之外的记录照常回传（Q4 按域冻结，不是整条通道停摆）。
//  3. 最后才看能不能回 online：必须「没有未裁决的卡」且「没有待回传」两条同时成立。
//     只看其中一条会在「已占坑但还没裁决完」或「裁决完了但还没推完」时提前放行。
func (r *Runtime) settle(ctx context.Context) {
	open, err := r.store.ListOpenConflicts(ctx)
	if err != nil {
		r.report(err)
		return
	}
	frozen := make(map[string]bool, len(open))
	for _, c := range open {
		frozen[c.Domain] = true
	}
	r.pending.SetFrozenDomains(frozen)

	stats, err := r.pushAll(ctx)
	if err != nil {
		r.report(err)
		return
	}
	// 推送本身可能刚制造出新的冲突卡（主节点判冲突），要重新数一遍。
	if stats.Conflicts > 0 {
		if open, err = r.store.ListOpenConflicts(ctx); err != nil {
			r.report(err)
			return
		}
	}
	if len(open) > 0 {
		if r.mode.Mode() != ModeConflictReview {
			if _, err := r.mode.CompleteReconcile(ctx, true); err != nil {
				r.report(err)
			}
		}
		return
	}
	pending, err := r.store.CountPending(ctx)
	if err != nil {
		r.report(err)
		return
	}
	if pending > 0 {
		return
	}
	if r.mode.Mode() != ModeOnline {
		if _, err := r.mode.CompleteReconcile(ctx, false); err != nil {
			r.report(err)
		}
	}
}

// pushAll 连推几批，直到没有可推的或到达上限。被拒的 pending 会留在库里，
// 上限保证一拍之内不会空转。
func (r *Runtime) pushAll(ctx context.Context) (PushStats, error) {
	var total PushStats
	now := time.Now()
	if !r.lastPush.IsZero() && now.Sub(r.lastPush) < r.cfg.PushInterval {
		return total, nil
	}
	r.lastPush = now
	for i := 0; i < pushDrainRounds; i++ {
		stats, err := r.pending.PushOnce(ctx)
		total.Pushed += stats.Pushed
		total.Applied += stats.Applied
		total.Conflicts += stats.Conflicts
		total.Rejected += stats.Rejected
		if err != nil {
			return total, err
		}
		if stats.Pushed == 0 {
			break
		}
	}
	return total, nil
}

// syncReplica 在线时把主节点的变更流追到本地副本。只在 online 跑：合并阶段必须由
// Reconciler 逐页处理，直接追平会绕过三方比对。
//
// 返回值是「这一拍真的去拉过」，不是「拉到条数」：节流跳过时调用方不该再跑一遍
// 跟随动作（账户表采纳），否则每秒一拍都在白比较整份账户表。
func (r *Runtime) syncReplica(ctx context.Context) bool {
	now := time.Now()
	if !r.lastSync.IsZero() && now.Sub(r.lastSync) < r.cfg.ReplicaInterval {
		return false
	}
	r.lastSync = now
	if _, err := r.source.SyncOnce(ctx); err != nil {
		r.report(err)
	}
	return true
}

// applyOnlineUsers 在线时把主控的账户表采纳进本机权威存储。
//
// 为什么在线就要采纳，而不是等掉线交接：经主控 /relay/<name>/ 进来的请求带的是
// **主控那边的账户**（跨机器只能对齐用户名）。这台机器的账户表若只有它自己的
// admin，Workspace("xiaokubao") 会落到 emptyWorkspace —— 页面打得开、内容全空，
// 这正是 relay 用起来的默认状态。
//
// 只做 users 一个域：别的域（偏好/节点表/提示词）在线时由控制面转发直接读写主控，
// 本地那份只给离线用；账户表不一样，它是请求进门时的身份解析依据，在线也绕不开。
func (r *Runtime) applyOnlineUsers(ctx context.Context) {
	if r == nil || r.registry == nil {
		return
	}
	if _, err := r.registry.Get(DomainUsers); err != nil {
		return // 这套部署没注册 users 域，不关本函数的事
	}
	if err := r.applyReplicaDomain(ctx, DomainUsers); err != nil {
		r.report(err)
	}
}

// ensureHandover 每次进入 offline-local 只交接一次；翻到别的模式后清标记，
// 下一次掉线要按当时的副本重新交接。
func (r *Runtime) ensureHandover(ctx context.Context) error {
	if r.handed.Load() {
		return nil
	}
	if err := r.Handover(ctx); err != nil {
		return err
	}
	r.handed.Store(true)
	return nil
}

func (r *Runtime) modeChanged(from, to Mode) {
	r.handed.Store(false)
	if r.cfg.OnModeChange != nil {
		r.cfg.OnModeChange(from, to)
	}
}

func (r *Runtime) report(err error) {
	if err != nil && r.cfg.OnError != nil {
		r.cfg.OnError(err)
	}
}
