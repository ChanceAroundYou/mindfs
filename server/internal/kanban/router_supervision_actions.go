package kanban

import (
	"errors"
	"fmt"
	"strings"
)

// 主动监管的写入动作（S1 影子 / S2 有限执行）。它们只在带 supervision 块的
// 运行期事件回合可用：观测（S0）给出「哪些节点失败、失败属于哪一类」，这里把
// 观测变成动作。自由度改造后不再按「是否用户留言」设确认门槛；2026-12-17
// 重设计裁决进一步移除了动作预算与取消互斥（spec：不用动作次数限制或重复
// 审批限制 Router 的流程选择），只保留目标解析、转录证据与审批保护边界。

const (
	supervisionRetryReason  = "supervisor_retry"
	supervisionResumeReason = "supervisor_resume"
)

// supervisionIsWriteAction 报这个动作是不是「监管写入」：影子模式只记录、on 才执行。
func supervisionIsWriteAction(kind RouterActionKind) bool {
	switch kind {
	case RouterActionRetryNode, RouterActionNotifyUser, RouterActionResumeRun, RouterActionEscalate,
		RouterActionCancelNode, RouterActionCancelRun:
		return true
	default:
		return false
	}
}

// validateSupervisionActions 校验监管写入动作。影子模式同样要过这一关：影子
// 记录的是「本来会发生什么」，因此可重试性与参数必须与 on 一致。
func validateSupervisionActions(brief *SituationBrief, actions []RouterAction, _ RouterConfig) error {
	var obs *SupervisionObservation
	if brief != nil {
		obs = brief.Supervision
	}
	for _, action := range actions {
		switch action.Kind {
		case RouterActionRetryNode:
			mode := strings.TrimSpace(action.SessionMode)
			if mode != "" && mode != RouterSessionModeNew && mode != RouterSessionModeContinue {
				return fmt.Errorf("retry_node has invalid session_mode %q", action.SessionMode)
			}
			if strings.TrimSpace(action.BoundSessionKey) != "" && mode != RouterSessionModeContinue {
				return errors.New("retry_node session_key requires session_mode=continue")
			}
			if obs == nil {
				return errors.New("retry_node needs a runflow run to act on; this task has no run")
			}
			target, ok := supervisionFailedNode(obs, action)
			if !ok {
				return fmt.Errorf("retry_node targets an unknown failed node (node_run_id=%q): %s",
					action.RunflowNodeID, supervisionFailedNodeList(obs))
			}
			// recovery-pending 只在读过会话后才许重试：结果没落定意味着旧尝试
			// 可能还在远端跑着，不看转录直接开新尝试就是 #78 的重复启动源头。
			// brief 已注入进度（target.Progress）或本回合调过 read 工具，
			// 两种证据任一成立即可；都没有就拒绝，决策走 rejected 回路重来。
			if target.Status == RunflowNodePending && target.PendingReason == RunflowNodePendingReasonRecoveryRequired && target.Progress == nil && !transcriptEvidence(brief) {
				return fmt.Errorf("retry_node on recovery-pending node %s requires transcript evidence "+
					"(brief progress or a router_read_node_session call this turn)", target.NodeID)
			}
		case RouterActionCancelNode, RouterActionCancelRun:
			if obs == nil {
				return fmt.Errorf("%s needs a runflow run to act on; this task has no run", action.Kind)
			}
			if err := validateCancelAction(obs, action); err != nil {
				return err
			}
		case RouterActionRestoreNode:
			if obs == nil {
				return errors.New("restore_node needs a runflow run to act on; this task has no run")
			}
			// 恢复的节点必须在本 Run 的 unknown 或 cancelled 列表里。
			// 校验层只保证动作合法性；真正的恢复由 apply 层调用 store.RestoreRunflowNode。
			if err := validateRestoreAction(obs, action); err != nil {
				return err
			}
		case RouterActionReconcileNodeState:
			if obs == nil {
				return errors.New("reconcile_node_state needs a runflow run to act on; this task has no run")
			}
			if err := validateReconcileAction(obs, action); err != nil {
				return err
			}
		case RouterActionSetNodeStatus:
			if obs == nil {
				return errors.New("set_node_status needs a runflow run to act on; this task has no run")
			}
			if err := validateSetNodeStatusAction(brief, obs, action); err != nil {
				return err
			}
		case RouterActionInterruptNode:
			if obs == nil {
				return errors.New("interrupt_node needs a runflow run to act on; this task has no run")
			}
			if err := validateInterruptAction(obs, action); err != nil {
				return err
			}
		case RouterActionSendToNode:
			if err := validateSendToNodeAction(brief, action); err != nil {
				return err
			}
		case RouterActionResumeRun:
			if obs == nil {
				return errors.New("resume_node needs a runflow run to act on; this task has no run")
			}
			if action.NodeID != "" {
				row, ok := obs.resumeTargets[action.NodeID]
				if !ok || row != action.RunflowNodeID || action.RunID != obs.RunID {
					return errors.New("resume_node target changed")
				}
				continue
			}
			if len(obs.OpenNodes) == 0 {
				return errors.New("resume_run is not allowed: this run has no open nodes left")
			}
		case RouterActionPauseTask:
			// 执行层控制不依赖 supervision 开关：事实由 brief 的 Execution 快照
			// 提供，合法性由 Service.Pause 的状态机兜底。reason 可选，
			// 但有长度上限（复用 cancel 的 body 上限）。
			if len(action.Body) > routerActionBodyMaxBytes {
				return fmt.Errorf("%s reason exceeds %d bytes", action.Kind, routerActionBodyMaxBytes)
			}
		case RouterActionEscalate:
			// escalate 是向用户升级说明，不绑定 Run 事实：有没有观测块都不是
			// 它的权限来源（二十四章：权威跟着事实与权限策略走）。
			if strings.TrimSpace(action.Body) == "" {
				return errors.New("escalate summary required")
			}
			if len(action.Body) > routerActionBodyMaxBytes {
				return fmt.Errorf("escalate summary exceeds %d bytes", routerActionBodyMaxBytes)
			}
		case RouterActionNotifyUser:
			if strings.TrimSpace(action.Body) == "" {
				return errors.New("notify_user body required")
			}
			if len(action.Body) > routerActionBodyMaxBytes {
				return fmt.Errorf("notify_user body exceeds %d bytes", routerActionBodyMaxBytes)
			}
		}
	}
	return nil
}

// supervisionFailedNode 按工具当轮解析出的 RunflowNodeID 定位失败节点；缺 ID 时
// 退回 NodeID（Reason 字段由工具填成节点名），保证手工构造的动作也能被校验。
func supervisionFailedNode(obs *SupervisionObservation, action RouterAction) (SupervisionNodeState, bool) {
	if obs == nil {
		return SupervisionNodeState{}, false
	}
	runflowNodeID := strings.TrimSpace(action.RunflowNodeID)
	if action.Reopen {
		for _, node := range obs.CompletedNodes {
			if runflowNodeID != "" && node.RunflowNodeID == runflowNodeID && node.Status == RunflowNodeSuccess {
				return node, true
			}
		}
		return SupervisionNodeState{}, false
	}
	nodeID := strings.TrimSpace(action.Reason)
	for _, nodes := range [][]SupervisionNodeState{obs.FailedNodes, obs.EvidenceFailedNodes, obs.UnknownNodes} {
		for _, node := range nodes {
			if runflowNodeID != "" && node.RunflowNodeID == runflowNodeID {
				return node, true
			}
			if runflowNodeID == "" && nodeID != "" && node.NodeID == nodeID {
				return node, true
			}
		}
	}
	return SupervisionNodeState{}, false
}

// validateCancelAction 校验取消两档的参数与保护边界。最小够用原则在参数层
// 也成立：cancel_node 必须指向本轮还开着的节点。任务级取消属用户面控制，
// 不是 Router 动作（G-WTQ 删除 cancel_task）。
func validateCancelAction(obs *SupervisionObservation, action RouterAction) error {
	switch action.Kind {
	case RouterActionCancelNode:
		runflowNodeID := strings.TrimSpace(action.RunflowNodeID)
		if runflowNodeID == "" {
			return fmt.Errorf("cancel_node requires node_run_id; open nodes: %s", supervisionOpenNodeList(obs))
		}
		var target *SupervisionNodeState
		for i := range obs.OpenNodes {
			if obs.OpenNodes[i].RunflowNodeID == runflowNodeID {
				target = &obs.OpenNodes[i]
				break
			}
		}
		if target == nil {
			return fmt.Errorf("cancel_node targets a node that is not open in this run (node_run_id=%q): %s",
				runflowNodeID, supervisionOpenNodeList(obs))
		}
		// 用户裁定：停在等待上的节点不自动取消 —— 审批/回答只能由人给出。
		if target.NodeKind == NodeKindHumanGate || (target.Status == RunflowNodePending && workflowNodeAwaitingUser(target.PendingReason)) {
			return fmt.Errorf("cancel_node is not allowed on %s (%s): a node waiting for approval can only be approved or rejected by the user",
				target.NodeID, target.NodeKind)
		}
	case RouterActionCancelRun:
		if len(obs.OpenNodes) == 0 {
			return errors.New("cancel_run is not allowed: this run has no open nodes left")
		}
		// 用户裁定：cancel_run 能关闭停在等待上的节点（给 Router 更大自由度，减少
		// 人工介入），实现层 cancellableRunflowNodeStatuses 含 pending。但 human_gate
		// 也停在等待上 —— 审批只能由人批准或驳回，不能被自动收口，所以这里
		// 显式拒绝，与 cancel_node 的保护边界一致。
		for _, node := range obs.OpenNodes {
			if node.NodeKind == NodeKindHumanGate && node.Status == RunflowNodePending && workflowNodeAwaitingUser(node.PendingReason) {
				return fmt.Errorf("cancel_run is not allowed: node %s (%s) is waiting for approval and can only be approved or rejected by the user",
					node.NodeID, node.NodeKind)
			}
		}
	}
	return nil
}

func supervisionOpenNodeList(obs *SupervisionObservation) string {
	if obs == nil || len(obs.OpenNodes) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(obs.OpenNodes))
	for _, node := range obs.OpenNodes {
		parts = append(parts, fmt.Sprintf("%s(%s)", node.NodeID, node.Status))
	}
	return strings.Join(parts, ", ")
}

func supervisionFailedNodeList(obs *SupervisionObservation) string {
	if obs == nil {
		return "none"
	}
	nodes := append(append([]SupervisionNodeState{}, obs.FailedNodes...), obs.EvidenceFailedNodes...)
	nodes = append(nodes, obs.UnknownNodes...)
	if len(nodes) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(nodes))
	for _, node := range nodes {
		parts = append(parts, fmt.Sprintf("%s(%s)", node.NodeID, node.FailureKind))
	}
	return strings.Join(parts, ", ")
}

// supervisionActionSplit 按模式切分动作：
//   - on：监管动作照常执行；
//   - shadow：监管动作只留在决策里（remembered），不产生任何副作用；
//   - 汇报类动作两种模式都执行。
//
// supervisionActionSplit 把决策分成「会执行」和「影子记录」两堆。
//
// 只有 shadow 是干跑：它记录本来会发生什么但不落库。off 与 on 都执行 ——
// 控制权不再要求 supervision.mode=on（用户 2026-12-16 决策），off 仍会带上
// 观测事实与预算校验，区别只在 on 保留监管提示语义。
func supervisionActionSplit(mode RouterSupervisionMode, actions []RouterAction) (applicable, shadowed []RouterAction) {
	for _, action := range actions {
		if supervisionIsWriteAction(action.Kind) && mode == RouterSupervisionShadow {
			shadowed = append(shadowed, action)
			continue
		}
		applicable = append(applicable, action)
	}
	return applicable, shadowed
}

func supervisionRestorableNodeList(obs *SupervisionObservation) string {
	if obs == nil {
		return "none"
	}
	var parts []string
	for _, node := range obs.UnknownNodes {
		parts = append(parts, fmt.Sprintf("%s(unknown)", node.NodeID))
	}
	for _, node := range obs.CancelledNodes {
		parts = append(parts, fmt.Sprintf("%s(cancelled)", node.NodeID))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}

func validateRestoreAction(obs *SupervisionObservation, action RouterAction) error {
	if obs == nil {
		return errors.New("restore_node needs a runflow run to act on; this task has no run")
	}
	// 恢复的节点必须在本 Run 的 unknown 或 cancelled 列表里。
	for i := range obs.UnknownNodes {
		if obs.UnknownNodes[i].RunflowNodeID == action.RunflowNodeID {
			return nil
		}
	}
	for i := range obs.CancelledNodes {
		if obs.CancelledNodes[i].RunflowNodeID == action.RunflowNodeID {
			return nil
		}
	}
	return fmt.Errorf("restore_node targets node_run %s which is not a cancelled/unknown node of this run; "+
		"restorable nodes: %s", action.RunflowNodeID, supervisionRestorableNodeList(obs))
}

// validateSetNodeStatusAction 校验「消除临时状态」这条动作。
//
// 与 retry_node 的关键差别：retry 对 unknown 要求转录证据，是为了防止**重复启动**
// （旧尝试可能还在跑，开新的就是两份活）。定状态不开新尝试，所以不需要那道闸；
// 但要把 unknown 定成 success 必须有据可依，否则就是凭空改写结论。据的要求落在
// reason 上：工具层已经强制必填，这里再要求本回合**真的读过会话或 brief 带了进度**，
// 与 retry 用的是同一种证据口径，只是拦的对象不同。
func validateSetNodeStatusAction(brief *SituationBrief, obs *SupervisionObservation, action RouterAction) error {
	if obs == nil {
		return errors.New("set_node_status needs a runflow run to act on; this task has no run")
	}
	if !settableNodeStatuses[action.Status] {
		return fmt.Errorf("set_node_status status %q is not settable (queued|success|fail|skipped)", action.Status)
	}
	if strings.TrimSpace(action.Body) == "" {
		return errors.New("set_node_status requires a reason saying what the session actually shows")
	}
	target, ok := supervisionResolvableNode(obs, action.NodeID)
	if !ok {
		return fmt.Errorf("set_node_status targets node %s which is not an unverified/cancelled/unknown/failed node of this run; "+
			"resolvable nodes: %s", action.NodeID, supervisionResolvableNodeList(obs))
	}
	// 定成 success 是最重的一步：它等于宣称活干完了、下游可以继续。必须有据。
	if action.Status == RunflowNodeSuccess && target.Progress == nil && !transcriptEvidence(brief) {
		return fmt.Errorf("set_node_status success on node %s requires transcript evidence "+
			"(brief progress or a router_read_node_session call this turn)", target.NodeID)
	}
	return nil
}

// validateReconcileAction 只要求目标是本轮的节点。校正不改执行，所以它不需要
// 「本回合读过会话」那种证据；「有没有行可依据、投影是不是被取代冻结」由 apply
// 层带理由回报，不在这里挡。
func validateReconcileAction(obs *SupervisionObservation, action RouterAction) error {
	nodeID := strings.TrimSpace(action.NodeID)
	if nodeID == "" {
		return nil
	}
	for i := range obs.OpenNodes {
		if obs.OpenNodes[i].NodeID == nodeID {
			return nil
		}
	}
	return fmt.Errorf("reconcile_node_state targets %q, which is not an open node of run %s; open nodes: %s",
		nodeID, obs.RunID, supervisionOpenNodeList(obs))
}

// validateInterruptAction 要求目标是本 Run 里正在运行的那一个节点。
//
// 打断只对「有活回合」的行有意义：queued 还没起、waiting_user 在等人、
// success/fail/skipped/cancelled 已经收敛 —— 对这些行调用打断是空操作，
// 校验层拒绝比让 apply 层返回 nil 更诚实（后者会让 Router 以为打断了什么）。
func validateInterruptAction(obs *SupervisionObservation, action RouterAction) error {
	runflowNodeID := strings.TrimSpace(action.RunflowNodeID)
	if runflowNodeID == "" {
		return fmt.Errorf("interrupt_node requires node_run_id; running nodes: %s", supervisionRunningNodeList(obs))
	}
	if _, ok := supervisionRunningNodeByRun(obs, runflowNodeID); !ok {
		return fmt.Errorf("interrupt_node targets a node that is not running in this run (node_run_id=%q): %s",
			runflowNodeID, supervisionRunningNodeList(obs))
	}
	return nil
}

// validateSendToNodeAction 是统一通信入口的回归校验：只检查话与模式，目标节点
// 所在状态由应用层按真实节点事实判定并给出投递/排队/修复指引。
func validateSendToNodeAction(brief *SituationBrief, action RouterAction) error {
	if strings.TrimSpace(action.Body) == "" {
		return errors.New("send_to_node requires body: the words you want sent into the node session")
	}
	if len(action.Body) > routerSendBodyLimit {
		return fmt.Errorf("send_to_node body exceeds %d bytes", routerSendBodyLimit)
	}
	switch strings.TrimSpace(action.Mode) {
	case "", "queue", "interrupt":
	default:
		return fmt.Errorf("send_to_node mode %q is invalid (want queue|interrupt)", action.Mode)
	}
	nodeID := strings.TrimSpace(action.NodeID)
	runflowNodeID := strings.TrimSpace(action.RunflowNodeID)
	if nodeID == "" && runflowNodeID == "" {
		return fmt.Errorf("send_to_node requires node_id; known nodes: %s", routerBriefNodeIDList(brief, supervisionOfBrief(brief)))
	}
	var obs *SupervisionObservation
	if brief != nil {
		obs = brief.Supervision
	}
	if runflowNodeID != "" {
		if obs != nil {
			if target, ok := supervisionRunningNodeByRun(obs, runflowNodeID); ok {
				if target.NodeKind != "" && target.NodeKind != NodeKindAgent {
					return fmt.Errorf("send_to_node cannot reach %s: a %s node has no agent session and no human approval flow（人工审批/MCP 动作请走审批流程）", target.NodeID, target.NodeKind)
				}
				return nil
			}
		}
		if nodeID == "" {
			return fmt.Errorf("send_to_node node_run_id=%q is not in this run; known nodes: %s",
				runflowNodeID, routerBriefNodeIDList(brief, obs))
		}
	}
	if nodeID != "" {
		card, ok := routerBriefNodeCard(brief, nodeID)
		if ok {
			if card.Kind != "" && card.Kind != NodeKindAgent {
				return fmt.Errorf("send_to_node cannot reach %s: a %s node has no agent session and no human approval flow（人工审批/MCP 动作请走审批流程）", nodeID, card.Kind)
			}
			if err := sendToNodeStatusError(nodeID, card.Status, card.PendingReason); err != nil {
				return err
			}
			return nil
		}
		if target, ok := supervisionNodeByID(obs, nodeID); ok {
			if target.NodeKind != "" && target.NodeKind != NodeKindAgent {
				return fmt.Errorf("send_to_node cannot reach %s: a %s node has no agent session and no human approval flow（人工审批/MCP 动作请走审批流程）", nodeID, target.NodeKind)
			}
			if err := sendToNodeStatusError(nodeID, target.Status, target.PendingReason); err != nil {
				return err
			}
			return nil
		}
		// 运行期事件回合的 brief 可能不带节点卡片；目标存在性由 apply 层按库核实。
		if brief == nil || (brief.LatestRun == nil && brief.EventRun == nil && brief.ActiveExecution == nil && obs == nil) {
			return nil
		}
		return fmt.Errorf("node %s is not in this run; known nodes: %s", nodeID, routerBriefNodeIDList(brief, obs))
	}
	return nil
}

func supervisionOfBrief(brief *SituationBrief) *SupervisionObservation {
	if brief == nil {
		return nil
	}
	return brief.Supervision
}

func supervisionRunningNodeByRun(obs *SupervisionObservation, runflowNodeID string) (*SupervisionNodeState, bool) {
	if obs == nil {
		return nil, false
	}
	for i := range obs.OpenNodes {
		if obs.OpenNodes[i].RunflowNodeID == runflowNodeID && obs.OpenNodes[i].Status == RunflowNodeRunning {
			return &obs.OpenNodes[i], true
		}
	}
	return nil, false
}
