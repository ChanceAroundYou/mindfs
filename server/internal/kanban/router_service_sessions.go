package kanban

import (
	"context"
	"log"
	"strings"
	"sync"
	"time"
)

// Codex 每轮使用独立线程。会话表的 key 用于查转录，不是下一轮的 resume ID。
func (config RouterConfig) ephemeralTaskRouter() bool {
	return strings.EqualFold(strings.TrimSpace(config.Agent), "codex")
}

// 比较本轮最终生效的配置。显式换模型可以清空 effort，不能重新 Normalized。
func (record *RouterSessionRecord) taskRuntimeChanged(config RouterConfig, promptHash string) bool {
	agent, effort := record.Agent, record.Effort
	if agent == "" { // 旧会话未记录执行档，按当时的 Claude 默认值解释。
		agent = defaultRouterAgent
		if effort == "" {
			effort = defaultRouterEffort
		}
	}
	return record.PromptHash != promptHash || agent != config.Agent ||
		record.Model != config.Model || effort != config.Effort
}

func (rs *RouterService) prepareSessionKey(ctx context.Context, agent RouterAgent, rootID, taskID string, config RouterConfig, promptHash string) string {
	record, err := rs.store.Session(ctx, RouterScopeTask, taskID)
	if err != nil || record == nil {
		return ""
	}
	if record.Status == RouterSessionClosed {
		return ""
	}
	if record.taskRuntimeChanged(config, promptHash) {
		// 先关旧进程和工具绑定，保留 MindFS 会话记录与转录。
		if err := agent.CloseRouterSession(ctx, rootID, record.SessionKey); err != nil {
			log.Printf("[router] session.close_on_config_change.error task=%s err=%v", taskID, err)
		} else if err := rs.store.UpdateSessionStatus(ctx, RouterScopeTask, taskID, RouterSessionClosed, ""); err != nil {
			log.Printf("[router] session.status.error task=%s err=%v", taskID, err)
		}
		return ""
	}
	if config.ephemeralTaskRouter() || record.Status == RouterSessionFailed {
		return ""
	}
	return record.SessionKey
}

func (rs *RouterService) recordSession(ctx context.Context, config RouterConfig, promptHash, taskID, rootID string, result RouterAgentResult, status, errText string) {
	sessionKey := strings.TrimSpace(result.SessionKey)
	if sessionKey == "" {
		return
	}
	if err := rs.store.UpsertSession(ctx, &RouterSessionRecord{
		Scope:      RouterScopeTask,
		OwnerID:    taskID,
		RootID:     rootID,
		SessionKey: sessionKey,
		Agent:      config.Agent,
		Model:      config.Model,
		Effort:     config.Effort,
		ConfigDir:  result.ConfigDir,
		Cwd:        result.Cwd,
		PromptHash: promptHash,
		Status:     status,
		LastError:  errText,
		LastTurnAt: time.Now().UTC(),
	}); err != nil {
		log.Printf("[router] session.upsert.error task=%s err=%v", taskID, err)
	}
}

func (rs *RouterService) closeSession(ctx context.Context, taskID, reason string) {
	if rs.store == nil {
		return
	}
	record, err := rs.store.Session(ctx, RouterScopeTask, taskID)
	if err != nil || record == nil {
		return
	}
	if agent := rs.agent(); agent != nil && record.SessionKey != "" {
		if err := agent.CloseRouterSession(ctx, record.RootID, record.SessionKey); err != nil {
			log.Printf("[router] session.close.error task=%s err=%v", taskID, err)
		}
	}
	if err := rs.store.UpdateSessionStatus(ctx, RouterScopeTask, taskID, RouterSessionClosed, ""); err != nil {
		log.Printf("[router] session.status.error task=%s err=%v", taskID, err)
		return
	}
	// reason 只进日志：关闭是正常生命周期（空闲超时、任务删除），把 "idle timeout"
	// 写进 last_error 会让每一条已关闭的会话在排查时都像出过错。
	log.Printf("[router] session.closed task=%s reason=%s", taskID, reason)
}

// sweepIdleSessions 关闭长时间没有回合的 Router runtime。只关进程内 runtime，
// 不删 manager 会话行：下次回合仍能 resume，转录也仍可读。
// turnGate 返回任务级回合锁。turnGates 不像 lanes 那样在 CloseTask 时删除：
// 锁对象必须全程同一份，否则在跑的回合与正要开始的清扫会各持一把，互斥失效。
func (rs *RouterService) turnGate(taskID string) *sync.Mutex {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.turnGates == nil {
		rs.turnGates = make(map[string]*sync.Mutex)
	}
	gate := rs.turnGates[taskID]
	if gate == nil {
		gate = &sync.Mutex{}
		rs.turnGates[taskID] = gate
	}
	return gate
}

// runRouterTurn 是回合入口。整个回合持有任务级回合锁：会话打开、工具绑定与
// 空闲清扫互斥，避免清扫在 OpenSession 中途把会话关掉（#152）。
func (rs *RouterService) runRouterTurn(taskID string, trigger RouterTrigger) {
	gate := rs.turnGate(taskID)
	gate.Lock()
	defer gate.Unlock()
	rs.runRouterTurnLocked(taskID, trigger)
}

func (rs *RouterService) sweepIdleSessions(idleClose time.Duration) {
	ticker := time.NewTicker(routerSweepInterval(idleClose))
	defer ticker.Stop()
	for {
		select {
		case <-rs.closed:
			return
		case <-ticker.C:
			if next := rs.service.RouterConfig().IdleClose; next > 0 && next != idleClose {
				idleClose = next
				ticker.Reset(routerSweepInterval(next))
			}
			rs.sweepIdleOnce(idleClose)
		}
	}
}

func routerSweepInterval(idleClose time.Duration) time.Duration {
	interval := idleClose / 4
	if interval < 50*time.Millisecond {
		interval = 50 * time.Millisecond
	}
	if interval > time.Minute {
		interval = time.Minute
	}
	return interval
}

func (rs *RouterService) sweepIdleOnce(idleClose time.Duration) {
	if rs == nil || rs.store == nil {
		return
	}
	rs.checkQuietProjectTurns(time.Now())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	records, err := rs.store.ListSessions(ctx, RouterScopeTask, rs.rootID)
	if err != nil {
		return
	}
	now := time.Now().UTC()
	for _, record := range records {
		if record == nil || record.Status != RouterSessionActive || record.LastTurnAt.IsZero() {
			continue
		}
		if now.Sub(record.LastTurnAt) < idleClose {
			continue
		}
		// LastTurnAt 只在回合结束时刷新：空闲数小时后的第一轮一开始，它仍是旧
		// 值，清扫会把正在 OpenSession 的会话关掉（#152）。TryLock 失败说明
		// 回合在跑，跳过；回合结束会写新的 LastTurnAt，下一拍再判。
		gate := rs.turnGate(record.OwnerID)
		if !gate.TryLock() {
			continue
		}
		rs.closeSession(ctx, record.OwnerID, "idle timeout")
		gate.Unlock()
	}
	rs.sweepIdleProjectContexts(ctx, idleClose, now)
}

type routerModelTurnSetup struct {
	sessionKey string
	collector  *routerTurnCollector
	env        *routerToolEnv
	timeout    time.Duration
}

// prepareRouterModelTurn 统一普通留言与运行期事件/心跳回合的会话与工具环境
// 装配。检查本轮配置、提示词和会话状态后再决定是否复用。
func (rs *RouterService) prepareRouterModelTurn(ctx context.Context, agent RouterAgent, rootID, taskID string, config RouterConfig, promptHash, existingSessionKey string, brief *SituationBrief) routerModelTurnSetup {
	sessionKey := strings.TrimSpace(existingSessionKey)
	if sessionKey == "" {
		sessionKey = rs.prepareSessionKey(ctx, agent, rootID, taskID, config, promptHash)
	}
	collector := newRouterTurnCollector(config)
	configureRouterTurnScopeFromBrief(collector, brief, false)
	timeout := config.TurnTimeout
	if timeout <= 0 {
		timeout = defaultRouterTurnTimeout
	}
	return routerModelTurnSetup{
		sessionKey: sessionKey,
		collector:  collector,
		env:        rs.newRouterToolEnv(brief, collector),
		timeout:    timeout,
	}
}

// recordRouterSessionFailure 把失败落到 Router 会话表，所有回合来源同一路径。
func (rs *RouterService) recordRouterSessionFailure(ctx context.Context, config RouterConfig, promptHash, taskID, rootID, sessionKey, reason string) error {
	if rs == nil || rs.store == nil || strings.TrimSpace(sessionKey) == "" {
		return nil
	}
	return rs.store.UpsertSession(ctx, &RouterSessionRecord{
		Scope: RouterScopeTask, OwnerID: taskID, RootID: rootID,
		SessionKey: sessionKey, Agent: config.Agent, Model: config.Model, Effort: config.Effort,
		PromptHash: promptHash, Status: RouterSessionFailed, LastError: reason, LastTurnAt: time.Now().UTC(),
	})
}

// recordModelTurnFailure 把空回合/合成失败写入会话表，使下一次留言重新开会话
// 恢复，而不是复用已经异常的那一条。
func (rs *RouterService) recordModelTurnFailure(ctx context.Context, config RouterConfig, promptHash, taskID string, decision *RouterDecision, cause error) {
	if rs == nil || decision == nil || cause == nil {
		return
	}
	if err := rs.recordRouterSessionFailure(ctx, config, promptHash, taskID, decision.RootID, decision.RouterSessionKey, cause.Error()); err != nil {
		log.Printf("[router] session.upsert.error task=%s err=%v", taskID, err)
	}
}
