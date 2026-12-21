package kanban

import (
	"context"
	"strings"
)

// 节点会话进度注入（#78 复盘根因 1/2）：brief 原来只有调度投影（节点状态、
// idle 秒数），转录与工具调用从不进 brief，Router 只能靠自觉去调
// router_read_node_session——63% 的决策根本不调，却照样断言「已读会话确认进度」。
// 这里把三档进度（最近正文 + 最近工具调用 + 在途工具）直接挂进 Supervision
// 的节点状态：Router 不调工具也能看到，校验层也能据此判证据。
//
// 注入只发生在 turnBrief（决策时），不进 supervisionObservation：后者被事件
// 扫描复用且 payload 有 8 KiB 上限，塞转录会挤爆事件信封。

const (
	nodeProgressTextLimit = 600
	nodeProgressCallLimit = 3
)

// attachNodeProgress 把 brief 里 open/failed/unknown 节点的会话进度挂上。
// 会话键按节点取最新一尝试的行（与 briefNodeCards 同口径）；读不到（端口
// 未挂/会话为空）就留空——绝不用空结果冒充「没有进展」；任何一个节点挂上
// 非空进度即置 brief.TranscriptEvidence。
func (rs *RouterService) attachNodeProgress(ctx context.Context, store *TaskStore, brief *SituationBrief) {
	if rs == nil || rs.service == nil || brief == nil || brief.Supervision == nil || store == nil {
		return
	}
	// RunID 以监管块为准：事件回合的 attachRouterEventBrief 会把 LatestRun
	// 清成 nil（防串话），但监管块里 RunID 还在，节点行照样查得到。
	runID := strings.TrimSpace(brief.Supervision.RunID)
	if runID == "" && brief.LatestRun != nil {
		runID = brief.LatestRun.ID
	}
	if runID == "" {
		return
	}
	runflowNodes, err := store.ListRunflowNodes(ctx, runID)
	if err != nil {
		return
	}
	// 每个被监管的节点行按 RunflowNodeID 精确匹配：监管块里 state.RunflowNodeID 即
	// 该行行号，会话键从行上取。不再按节点取最新尝试——若监管块落的是旧
	// 尝试、节点已有更新尝试，旧转录正是要看的现场。
	sessionByRunflowNode := make(map[string]string, len(runflowNodes))
	for _, nr := range runflowNodes {
		if strings.TrimSpace(nr.SessionKey) != "" {
			sessionByRunflowNode[nr.ID] = nr.SessionKey
		}
	}
	obs := brief.Supervision
	groups := [][]SupervisionNodeState{obs.OpenNodes, obs.FailedNodes, obs.UnknownNodes, obs.EvidenceFailedNodes}
	for gi := range groups {
		for i := range groups[gi] {
			state := &groups[gi][i]
			sessionKey := sessionByRunflowNode[state.RunflowNodeID]
			if strings.TrimSpace(sessionKey) == "" {
				continue
			}
			if view := rs.service.nodeProgressView(ctx, brief.Task.RootID, sessionKey); view != nil {
				state.Progress = view
				brief.TranscriptEvidence = true
			}
		}
	}
}

// nodeProgressView 组装一个会话的三档进度。两者皆空返回 nil（调用方据此
// 不冒充「已读且无进展」）。
func (rs *Service) nodeProgressView(ctx context.Context, rootID, sessionKey string) *NodeProgressView {
	if rs == nil || strings.TrimSpace(sessionKey) == "" {
		return nil
	}
	view := &NodeProgressView{}
	if reader := rs.routerTranscriptReader(); reader != nil {
		if blocks, err := reader.ReadSessionBlocks(ctx, rootID, sessionKey); err == nil {
			for i := len(blocks) - 1; i >= 0; i-- {
				if blocks[i].Type == "text" && strings.TrimSpace(blocks[i].Text) != "" {
					view.LatestText = truncateRouterText(blocks[i].Text, nodeProgressTextLimit)
					break
				}
			}
		}
	}
	if reader := rs.routerToolCallReplayReader(); reader != nil {
		if calls, err := reader.ReadCompletedToolCalls(ctx, rootID, sessionKey); err == nil {
			view.Calls, _ = recentCallSummaries(calls, nodeProgressCallLimit)
			for i := len(calls) - 1; i >= 0; i-- {
				if calls[i].Status == "running" {
					view.InFlightTool = strings.TrimSpace(calls[i].Title)
					break
				}
			}
		}
	}
	if view.LatestText == "" && len(view.Calls) == 0 && view.InFlightTool == "" {
		return nil
	}
	return view
}

// detachNodeProgress 在 cap 溢出时把进度摘掉（可丢弃级，排在裁剪链最后）。
// 带在途工具的节点最后摘：长跑的可见性正是这批信息最值钱的场景。
func detachNodeProgress(brief *SituationBrief) bool {
	if brief == nil || brief.Supervision == nil {
		return false
	}
	obs := brief.Supervision
	groups := [][]SupervisionNodeState{
		obs.OpenNodes, obs.FailedNodes, obs.UnknownNodes, obs.EvidenceFailedNodes,
	}
	detached := false
	var inFlight []*SupervisionNodeState
	for gi := range groups {
		for i := range groups[gi] {
			state := &groups[gi][i]
			if state.Progress == nil {
				continue
			}
			if state.Progress.InFlightTool != "" {
				inFlight = append(inFlight, state)
				continue
			}
			state.Progress = nil
			detached = true
		}
	}
	// 还超上限才摘在途节点：一个个摘，摘完即停（判据在调用方的循环外）。
	for _, state := range inFlight {
		if briefSize(brief) <= routerBriefMaxBytes {
			break
		}
		state.Progress = nil
		detached = true
	}
	return detached
}

// assertsTranscriptRead 判定正文是否在声称已读会话/已核实进度。启发式只认
// 明确的「已读/确认过」句式；泛泛的「正在执行」叙述不拦——拦的是无证据的
// 第一人称完成式断言。
func assertsTranscriptRead(body string) bool {
	body = strings.TrimSpace(body)
	if body == "" {
		return false
	}
	for _, mark := range []string{
		"已读", "已查过", "已看过", "读过会话", "读了会话", "确认进度",
		"确认了进度", "确认过进度", "核实过", "我已确认", "已确认 worker",
		"已确认节点", "确认 worker", "确认节点在跑", "不存在工具调用",
		"未见任何工具调用", "没有工具调用记录", "没有任何工具调用",
	} {
		if strings.Contains(body, mark) {
			return true
		}
	}
	return false
}

// attachPendingQuestion 给 brief 挂上任务里仍开着的 Router 提问投影。新运行时
// 的真值是 Router 提问待办（pending_asks，source=router）；迁移期的旧提问卡
// 作为回退保留。这里覆盖预置 brief（coordinate 事件快照）——事件快照生产时点
// 与决策时点的 open 提问状态可能已经变了，必须按决策时点重查。
func (rs *RouterService) attachPendingQuestion(ctx context.Context, store *TaskStore, brief *SituationBrief) {
	if rs == nil || brief == nil || store == nil || strings.TrimSpace(brief.Task.ID) == "" {
		return
	}
	if ask, err := oldestOpenRouterQuestionAsk(ctx, store, brief.Task.ID); err == nil && ask != nil {
		question := RouterBriefPendingQuestion{ActivityID: ask.ID}
		if len(ask.Questions) > 0 {
			question.Question = ask.Questions[0].Question
			if len(ask.Questions[0].Options) > 0 {
				question.Options = map[string][]string{}
				for _, option := range ask.Questions[0].Options {
					question.Options["q_0"] = append(question.Options["q_0"], option.Label)
				}
			}
		}
		brief.PendingQuestion = &question
	} else {
		// 迁移期回退：旧运行时留在那张活动卡上的提问。
		items, listErr := NewActivityStore(store.db).List(ctx, brief.Task.ID)
		if listErr == nil {
			brief.PendingQuestion = briefPendingQuestion(items)
		}
	}
	asks, err := NewPendingAskStore(store.db).ListOpenPendingAsks(ctx, PendingAskFilter{
		TaskID: brief.Task.ID, Kind: PendingAskKindQuestion,
	})
	if err != nil {
		return
	}
	out := make([]RouterBriefPendingAsk, 0, len(asks))
	for _, ask := range asks {
		if ask.Source == PendingAskSourceRouter {
			continue
		}
		if ask.Status != PendingAskStatusPending && ask.Status != PendingAskStatusAnswering {
			continue
		}
		out = append(out, RouterBriefPendingAsk{
			AskID: ask.ID, TaskID: ask.TaskID, RunflowID: ask.RunflowID,
			NodeID: ask.NodeID, Source: string(ask.Source), Status: string(ask.Status),
			Questions: ask.Questions,
		})
	}
	brief.PendingAsks = out
}

// oldestOpenRouterQuestionAsk 取任务里最早一条仍开着的 Router 提问待办；
// 没有则返回 nil（提问卡真值已迁到 pending_asks）。
func oldestOpenRouterQuestionAsk(ctx context.Context, store *TaskStore, taskID string) (*PendingAsk, error) {
	asks, err := NewPendingAskStore(store.db).ListOpenPendingAsks(ctx, PendingAskFilter{
		TaskID: taskID, Kind: PendingAskKindQuestion, Source: PendingAskSourceRouter,
	})
	if err != nil {
		return nil, err
	}
	for i := range asks {
		if asks[i].Status == PendingAskStatusPending || asks[i].Status == PendingAskStatusAnswering {
			return &asks[i], nil
		}
	}
	return nil, nil
}

// transcriptEvidence 报告本回合是否有转录证据：brief 注入过进度，或回合内
// 调用过 router_read_node_session（readSession 成功后置位）。
func transcriptEvidence(brief *SituationBrief) bool {
	if brief == nil {
		return false
	}
	if brief.TranscriptEvidence {
		return true
	}
	if brief.Supervision != nil {
		obs := brief.Supervision
		groups := [][]SupervisionNodeState{obs.OpenNodes, obs.FailedNodes, obs.UnknownNodes, obs.EvidenceFailedNodes}
		for _, group := range groups {
			for _, state := range group {
				if state.Progress != nil {
					return true
				}
			}
		}
	}
	return false
}
