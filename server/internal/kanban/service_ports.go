package kanban

import (
	"context"
	"strings"
)

func (s *Service) SetRunner(runner Runner) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.Runner = runner
	s.mu.Unlock()
}

// SetWriterGate 注入 app 级共享的物理工作树写互斥。装配期调一次；所有账户的
// Kanban Service 必须拿到同一个实例，否则跨账户命中同一物理树时互斥失效。
func (s *Service) SetWriterGate(gate *WriterGate) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.WriterGate = gate
	s.mu.Unlock()
}

// SetParallelMainTree 打开/关闭「共享主树多任务并行」。装配期调一次；未调用时
// 默认为开（用户决策：默认并行，总开关只用来收回串行行为）。
func (s *Service) SetParallelMainTree(enabled bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.parallelMainTree = &enabled
	s.mu.Unlock()
}

// ParallelMainTree 报告共享主树并行是否开启；零值 Service 也返回 true。
func (s *Service) ParallelMainTree() bool {
	if s == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.parallelMainTree == nil || *s.parallelMainTree
}

// SetParallelBranches 打开/关闭「同一轮 Run 内 Agent 分支并发执行」。装配期调一次；
// 未调用时为关。写节点也进批：同一物理 workspace 的写由运行时 writer gate 串行化，
// 不同 workspace 真并行。
func (s *Service) SetParallelBranches(enabled bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.parallelBranches = &enabled
	s.mu.Unlock()
}

// ParallelBranches 报告只读分支并发是否开启；零值 Service 返回 false。
func (s *Service) ParallelBranches() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.parallelBranches != nil && *s.parallelBranches
}

// SetWorkflowNodeRunner 挂上 Workflow Agent 节点执行端口。装配期调一次。
func (s *Service) SetWorkflowNodeRunner(runner WorkflowNodeRunner) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.WorkflowNodeRunnerPort = runner
	s.mu.Unlock()
}

// SetActivityRunResumer 替换「唤醒 Run」端口；nil 时回落到 Service 自身。
// 装配期调一次（测试用它注入假实现，避免真起 driver）。
func (s *Service) SetActivityRunResumer(r ActivityRunResumer) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.runResumerOverride = r
	s.mu.Unlock()
}

func (s *Service) activityRunResumerPort() ActivityRunResumer {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	override := s.runResumerOverride
	s.mu.Unlock()
	if override != nil {
		return override
	}
	return s
}

// SetWorkflowCommentSender 挂上排队留言的续聊发送端口。装配期调一次；nil 时
// 到期的留言进入 blocked（needs-user），绝不假装已投递。
func (s *Service) SetWorkflowCommentSender(sender WorkflowCommentSender) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.WorkflowCommentSenderPort = sender
	s.mu.Unlock()
}

// SetRouterConfig 注入节点本地 Task Router 配置。装配期调一次；零值 = off。
func (s *Service) SetRouterConfig(config RouterConfig) {
	if s == nil {
		return
	}
	config = config.Normalized()
	s.mu.Lock()
	s.routerConfig = config
	var stopped []*RouterService
	for rootID, router := range s.routers {
		if config.ModeForRoot(rootID) == RouterModeOff {
			delete(s.routers, rootID)
			stopped = append(stopped, router)
		}
	}
	s.mu.Unlock()
	// 旧实例持有回合和工具回调，仅从缓存摘除不会使它们失效。
	for _, router := range stopped {
		router.Close()
	}
}

// RouterConfig 返回当前配置快照（已归一化）。
func (s *Service) RouterConfig() RouterConfig {
	if s == nil {
		return RouterConfig{}.Normalized()
	}
	s.mu.Lock()
	cfg := s.routerConfig
	s.mu.Unlock()
	if read := cfg.LiveTuning; read != nil {
		cfg.LiveTuning = nil
		if v, ok := read(); ok {
			cfg.Task = v.Task
			cfg.Agent, cfg.Model, cfg.Effort = v.Agent, v.Model, v.Effort
			cfg.TurnTimeout, cfg.IdleClose = v.TurnTimeout, v.IdleClose
			return cfg.Normalized()
		}
	}
	return cfg
}

// SetRouterAgent 挂上 Router 的 agent 适配器（api.AppContext 实现）。nil 时
// Router 不可用：shadow 会落 fallback，旧路径照常执行。
func (s *Service) SetRouterAgent(agent RouterAgent) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.routerAgent = agent
	s.mu.Unlock()
}

// SetRouterBroadcaster 挂上决策广播端口（每账户 StreamHub）。
func (s *Service) SetRouterBroadcaster(b RouterDecisionBroadcaster) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.routerBroadcaster = b
	s.mu.Unlock()
}

// RouterServiceForRoot 返回该 root 的 Router lane 管理器；mode=off 时返回 nil。
// 缓存保证同一任务的所有回合共用一条 lane（同任务串行、不同任务并行）。
func (s *Service) RouterServiceForRoot(rootID string) *RouterService {
	if s == nil {
		return nil
	}
	config := s.RouterConfig()
	if config.ModeForRoot(rootID) == RouterModeOff {
		return nil
	}
	// taskStore 自己会取 s.mu；必须先取出再拿锁，否则 newRouterService 在锁内
	// 再调 taskStore 会自锁。
	store, err := s.taskStore(rootID)
	if err != nil {
		return nil
	}
	s.mu.Lock()
	config = s.routerConfig
	if config.ModeForRoot(rootID) == RouterModeOff {
		s.mu.Unlock()
		return nil
	}
	if s.routers == nil {
		s.routers = make(map[string]*RouterService)
	}
	if existing := s.routers[rootID]; existing != nil {
		s.mu.Unlock()
		return existing
	}
	created := newRouterService(s, rootID, config, store)
	s.routers[rootID] = created
	s.mu.Unlock()
	// 失败通知需要重新读取服务。先发布实例并释放服务锁，避免递归构造或自锁。
	created.flushStartupNotices()
	if mode := config.ModeForRoot(rootID); created.store != nil && (mode == RouterModeRoute || mode == RouterModeCoordinate) {
		go created.watchInstructions()
	}
	return created
}

// CloseRouterTask 在删除任务时关掉 Router runtime 并清账。store 删除由
// TaskStore.DeleteTask 完成；这里只处理进程内 runtime。
func (s *Service) CloseRouterTask(ctx context.Context, rootID, taskID string) {
	if s == nil {
		return
	}
	rs := s.RouterServiceForRoot(rootID)
	if rs == nil {
		return
	}
	rs.CloseTask(ctx, taskID)
}

// SetSessionRunningProbe 挂上「会话是否在回复」的探测函数。装配期调一次。
func (s *Service) SetSessionRunningProbe(fn func(sessionKey string) bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.sessionRunningProbe = fn
	s.mu.Unlock()
}

// SetSessionLiveProbe 挂上「会话实时水位」的探测函数。装配期调一次。
//
// 与 SetSessionRunningProbe 并存而不是替换：收尾判据仍然只需要布尔值，
// ExecutionProbe 需要水位与最后活动时刻，二者读同一份 StreamHub 快照。
func (s *Service) SetSessionLiveProbe(fn func(sessionKey string) (SessionLiveState, bool)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.sessionLiveProbe = fn
	s.mu.Unlock()
}

// sessionLiveState 读会话实时水位；探针未装配时返回 ok=false。
func (s *Service) sessionLiveState(sessionKey string) (SessionLiveState, bool) {
	if s == nil {
		return SessionLiveState{}, false
	}
	s.mu.Lock()
	fn := s.sessionLiveProbe
	s.mu.Unlock()
	if fn == nil {
		return SessionLiveState{}, false
	}
	return fn(sessionKey)
}

// SetSessionRepointer 挂上 Router 的会话改目录端口；装配期调用一次。
func (s *Service) SetSessionRepointer(port ActivitySessionRepointer) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.sessionRepointer = port
	s.mu.Unlock()
}

// sessionRunning 报某个会话此刻是否在回复。探针没挂上（单测、老装配）时恒为 false，
// 调用方据此回落到状态判据 —— 见 sessionProbeConfigured。
func (s *Service) sessionRunning(sessionKey string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	fn := s.sessionRunningProbe
	s.mu.Unlock()
	if fn == nil || strings.TrimSpace(sessionKey) == "" {
		return false
	}
	return fn(sessionKey)
}

// sessionProbeConfigured 报探针是否已装配。没装配时收尾回落看 task.Status / 段状态，
// 否则「探针恒 false」会被读成「agent 一定没在跑」，把保护整个架空。
func (s *Service) sessionProbeConfigured() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessionRunningProbe != nil
}
