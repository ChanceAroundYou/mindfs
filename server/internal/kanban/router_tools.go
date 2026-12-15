package kanban

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
)

// Router 工具分两类：
//   - 只读（inspect_run）：立即执行，不写入 actions_json；
//   - 写入（say/run_workflow/...）：只记录动作并返回 {"status":"recorded","seq":N}。
//     P0 永不 apply；P1 在回合结束后按 seq 应用。
//
// 参数在这里做第一道校验（必填、枚举、跨任务 ID），跨动作约束由
// validateRouterActions 在回合结束后统一检查。

// 单条 say 的正文上限（Plan §17：单条 ≤4KB，整轮 ≤MaxBytes）。
const routerActionBodyMaxBytes = 4 * 1024

type routerTurnCollector struct {
	mu      sync.Mutex
	config  RouterConfig
	actions []RouterAction
	err     error
}

func newRouterTurnCollector(config RouterConfig) *routerTurnCollector {
	return &routerTurnCollector{config: config.Normalized()}
}

func (c *routerTurnCollector) record(action RouterAction) (RouterAction, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return RouterAction{}, c.err
	}
	if len(c.actions) >= c.config.MaxActions {
		return RouterAction{}, fmt.Errorf("too many actions: 本回合动作数已达上限（%d）；下一回合可继续", c.config.MaxActions)
	}
	// 形状冲突在工具调用时就拒绝，让模型在同一回合内改口。等到回合结束再
	// 整轮 rejected，模型已经没有机会补发被丢掉的执行动作（#158 现场：用户
	// 看到 say 文本，实际什么都没发生）。
	if err := c.checkSingleTurnShape(action); err != nil {
		return RouterAction{}, err
	}
	if action.Kind == RouterActionSay {
		says := 0
		for _, existing := range c.actions {
			if existing.Kind == RouterActionSay {
				says++
			}
		}
		if says >= c.config.MaxSay {
			return RouterAction{}, fmt.Errorf("too many say actions: max %d", c.config.MaxSay)
		}
	}
	action.Seq = len(c.actions)
	c.actions = append(c.actions, action)
	return action, nil
}

// checkSingleTurnShape 在记录动作前检查 ask_user 的组合约束。约束本身与
// validateSingleTurnAction 一致，区别是这里返回给模型，模型当轮就能改成
// 「先提问，下一轮再执行」；后者只作为回合结束的兜底。
//
// silent 仍走快照时的归一（与其它动作同轮时丢弃），不在这里报错：丢弃
// silent 不丢业务动作，报错反而会浪费一次模型回合。
func (c *routerTurnCollector) checkSingleTurnShape(action RouterAction) error {
	switch action.Kind {
	case RouterActionAskUser:
		// 关卡分支（回答开着的卡）不走 ask+say 的独占口径：它要能与执行/监管
		// 动作同轮（先答再推进，见 router_action_turn_shape.go）。记录动作前
		// 先放行，校验层再按 AnsweredCardID 绑定 brief 核对。
		if isQuestionCloseAction(action) {
			return nil
		}
		asks, says := 0, 0
		for _, existing := range c.actions {
			switch existing.Kind {
			case RouterActionAskUser:
				asks++
			case RouterActionSay:
				says++
			case RouterActionSilent:
				// silent 与其它动作同轮时会在快照里被丢弃，不算组合冲突。
			case RouterActionRenameTask:
				// 命名是元数据，不占执行/提问的口径。
			default:
				return fmt.Errorf("ask_user can only be combined with one say, not %s", existing.Kind)
			}
		}
		if asks > 0 {
			return errors.New("ask_user must appear once per turn")
		}
		if says > 1 {
			return errors.New("ask_user can only be combined with one say")
		}
	case RouterActionSay:
		asks, says := 0, 0
		for _, existing := range c.actions {
			switch existing.Kind {
			case RouterActionAskUser:
				asks++
			case RouterActionSay:
				says++
			}
		}
		if asks > 0 && says >= 1 {
			return errors.New("ask_user can only be combined with one say")
		}
	default:
		if action.Kind == RouterActionSilent {
			// silent 之后还有别的动作时它会被归一丢弃，不构成冲突。
			return nil
		}
		if action.Kind == RouterActionRenameTask {
			// 命名是元数据，可以和提问/执行同轮。
			return nil
		}
		for _, existing := range c.actions {
			// 发新卡与执行动作同轮仍拒绝；关卡分支不算冲突（见 ask 分支）。
			if existing.Kind == RouterActionAskUser && !isQuestionCloseAction(existing) {
				return fmt.Errorf("ask_user can only be combined with one say, not %s", action.Kind)
			}
		}
	}
	return nil
}

func (c *routerTurnCollector) snapshot() []RouterAction {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]RouterAction, len(c.actions))
	copy(out, c.actions)
	// 收集顺序不一定是应用顺序：ask_user 允许与一个 say 同轮，但占位回复必须由
	// say 先占用（见 router_action_turn_shape.go）。归一放在快照出口，校验、落库、
	// 重放与广播因此看到同一份顺序与同一套 Seq。
	return normalizeRouterActionOrder(out)
}

func (c *routerTurnCollector) fail(err error) {
	c.mu.Lock()
	if c.err == nil && err != nil {
		c.err = err
	}
	c.mu.Unlock()
}

func (e *routerToolEnv) record(action RouterAction) (string, error) {
	recorded, err := e.collector.record(action)
	if err != nil {
		return "", err
	}
	raw, _ := json.Marshal(map[string]any{"status": "recorded", "seq": recorded.Seq, "kind": recorded.Kind})
	return string(raw), nil
}

// validateRouterActions 做跨动作校验。返回的错误会让整条决策标 rejected，
// 而不是只丢坏动作：半套动作比没有动作更危险。
func validateRouterActions(brief *SituationBrief, actions []RouterAction, config RouterConfig) error {
	if len(actions) == 0 {
		return errors.New("router produced no actions")
	}
	if len(actions) > config.MaxActions {
		return fmt.Errorf("too many actions: 本回合动作数已达上限（%d）；下一回合可继续", config.MaxActions)
	}
	// startup_reconcile 只许汇报（say/notify_user/router_silent），执行动作一律
	// 禁止。提示词规则 11 原来只靠自觉——#78 里 startup 直接 retry_node 并
	// applied。这里落到校验层：拒绝走既有 rejected 回路让模型重来。
	if brief != nil && brief.Trigger.Kind == RouterTriggerStartup {
		for _, action := range actions {
			switch action.Kind {
			case RouterActionSay, RouterActionNotifyUser, RouterActionSilent:
			default:
				return fmt.Errorf("%s is not allowed in startup_reconcile (report-only turn)", action.Kind)
			}
		}
	}
	// 证据门：本回合没有转录证据（brief 未注入进度、也没调过 read 工具）时，
	// says/notify 不许声称「已读会话/确认进度」。#78 两条编造断言都死在这里。
	if !transcriptEvidence(brief) {
		for _, action := range actions {
			if (action.Kind == RouterActionSay || action.Kind == RouterActionNotifyUser) &&
				assertsTranscriptRead(action.Body) {
				return errors.New("say/notify_user asserts a transcript read but this turn has no transcript evidence " +
					"(call router_read_session first, or drop the claim)")
			}
		}
	}
	says := 0
	executions := 0
	completions := 0
	repoints := 0
	renames := 0
	totalBytes := 0
	for index, action := range actions {
		if action.Seq != index {
			return fmt.Errorf("action seq %d is not contiguous at index %d", action.Seq, index)
		}
		totalBytes += len(action.Body) + len(action.Question) + len(action.Summary)
		switch action.Kind {
		case RouterActionSay:
			says++
			if strings.TrimSpace(action.Body) == "" {
				return errors.New("say body required")
			}
			if len(action.Body) > routerActionBodyMaxBytes {
				return fmt.Errorf("say body exceeds %d bytes", routerActionBodyMaxBytes)
			}
		case RouterActionAskUser, RouterActionSilent:
			if err := validateSingleTurnAction(actions, action.Kind); err != nil {
				return err
			}
			// 关卡分支形状：必须带答案、必须绑定 brief 里开着的那张卡；
			// 发新卡分支维持「question 非空」原口径。两分支不能混载。
			if action.Kind == RouterActionAskUser {
				if err := validateAskUserActionShape(brief, action); err != nil {
					return err
				}
			}
		case RouterActionRenameTask:
			// 命名是元数据动作，可以和同轮的执行动作共存；名字本身必须站得住，
			// 因为决策落库后可能被重放。
			renames++
			name := normalizeRouterTaskName(action.TaskName)
			if name == "" {
				return errors.New("rename_task name required")
			}
			if units := routerTaskNameUnits(name); units > routerTaskNameMaxUnits {
				return fmt.Errorf("rename_task name has %d units, max %d", units, routerTaskNameMaxUnits)
			}
		case RouterActionCreateApproval:
			if err := validateCreateApprovalAction(brief, action); err != nil {
				return err
			}
		case RouterActionFinishWorktree:
			switch action.FinishMode {
			case "begin", "teardown":
			default:
				return fmt.Errorf("invalid finish_mode %q", action.FinishMode)
			}
		case RouterActionSessionMaintenance:
			switch action.MaintenanceAction {
			case "clean_locks":
			case "strip_images", "purge_empty":
				if strings.TrimSpace(action.SessionKey) == "" {
					return fmt.Errorf("%s requires session_key", action.Kind)
				}
				if action.MaintenanceAction == "purge_empty" && !action.Confirm {
					return errors.New("purge_empty requires confirm:true")
				}
			default:
				return fmt.Errorf("invalid maintenance_action %q", action.MaintenanceAction)
			}
		case RouterActionRepointSession:
			repoints++
			if strings.TrimSpace(action.SessionKey) == "" {
				return fmt.Errorf("%s requires session_key", action.Kind)
			}
			// target_path 不在这里判存在/绝对/目录：决策可能在重启后重放，
			// 文件系统状态会变；校验统一放在 usecase.RepointSession。
		case RouterActionRunWorkflow:
			executions++
			switch action.SessionMode {
			case "", RouterSessionModeNew, RouterSessionModeContinue:
			default:
				return fmt.Errorf("invalid session_mode %q", action.SessionMode)
			}
			// 临时图（Router 当场起草）不走控制面目录，但不能因为「不在目录里」
			// 就放行半张图：这里按与工具层同一套规则再校验一次（决策可能在
			// 重启后被重放，落库的动作必须自己站得住）。
			if action.Graph != nil {
				if action.WorkflowID != "" || action.VersionID != "" {
					return errors.New("run_workflow takes either graph or workflow_id/version_id, not both")
				}
				if _, err := sanitizeRouterGraph(action.Graph); err != nil {
					return err
				}
				break
			}
			// 运行期事件 brief 不带 workflow 目录，也不许开新执行：可用性检查
			// 交给运行期白名单（它会以「运行期事件回合不允许」拒绝），别在这里
			// 用「目录里没有」误导模型。
			if !isRuntimeEventBrief(brief) && briefHasWorkflow(brief, action.WorkflowID) == false {
				return fmt.Errorf("workflow %q is not available", action.WorkflowID)
			}
		case RouterActionSaveWorkflow:
			// 固化不是执行：不动当前 Run，也不与执行类动作互斥。但它写控制面，
			// 所以图必须自己站得住（决策落库后可能被重放）。
			scope := strings.TrimSpace(action.Scope)
			switch scope {
			case "":
				scope = WorkflowScopeProject
			case WorkflowScopeProject, WorkflowScopeGlobal:
			default:
				return fmt.Errorf("invalid scope %q", action.Scope)
			}
			if strings.TrimSpace(action.WorkflowID) == "" {
				return errors.New("save_workflow requires workflow_id")
			}
			if action.Graph != nil && action.DerivedFrom != "" {
				return errors.New("save_workflow takes either graph or base_workflow_id, not both")
			}
			if action.Graph == nil && action.DerivedFrom == "" {
				return errors.New("save_workflow requires graph or base_workflow_id")
			}
			if action.Graph != nil {
				if _, err := sanitizeRouterGraph(action.Graph); err != nil {
					return err
				}
			}
			action.Scope = scope
		case RouterActionMessageAgent:
			executions++
			if strings.TrimSpace(action.Body) == "" {
				return fmt.Errorf("%s body required", action.Kind)
			}
		case RouterActionDeliver:
			executions++
			if strings.TrimSpace(action.Body) == "" {
				return fmt.Errorf("%s body required", action.Kind)
			}
			if err := validateDeliverRecipient(brief, action); err != nil {
				return err
			}
		case RouterActionAnswerWaiting:
			// 答复停住的节点同样会起一次执行：与 run_workflow / message_agent
			// 互斥，模型不能在同一轮里既答复又另开一条执行。
			executions++
			if strings.TrimSpace(action.Body) == "" {
				return fmt.Errorf("%s body required", action.Kind)
			}
		case RouterActionComplete:
			completions++
			if strings.TrimSpace(action.Summary) == "" {
				return errors.New("complete_task summary required")
			}
			// 还有开着的提问卡时，先同轮关卡（ask_user + answers）再收口：
			// 卡是「还需要用户拍板」的唯一结构化痕迹，任务在卡开着时收掉，
			// 卡会被留在 waiting_user 里无人再答（#77）。
			if brief != nil && brief.PendingQuestion != nil {
				closes := false
				for _, other := range actions {
					if isQuestionCloseAction(other) && other.AnsweredCardID == brief.PendingQuestion.ActivityID {
						closes = true
						break
					}
				}
				if !closes {
					return fmt.Errorf("complete_task requires closing pending question %s in the same turn (ask_user with answers)", brief.PendingQuestion.ActivityID)
				}
			}
			// 已经收过尾的任务没有「再做一轮」的余地；再补一次只会覆盖原结论。
			switch brief.Task.Status {
			case StatusSuccess, StatusFail, StatusCancelled:
				return fmt.Errorf("complete_task is not allowed on a %s task", brief.Task.Status)
			}
		case RouterActionRecordAcceptance:
			if _, err := normalizeAcceptanceItems(action.Items); err != nil {
				return err
			}
			switch brief.Task.Status {
			case StatusSuccess, StatusFail, StatusCancelled:
				return fmt.Errorf("record_acceptance is not allowed on a %s task", brief.Task.Status)
			}
		case RouterActionSetNodeModel:
			if err := validateNodeAdminAction(brief, action); err != nil {
				return err
			}
			if strings.TrimSpace(action.Model) == "" {
				return errors.New("set_node_model model required")
			}
			if len(action.Model) > 64 {
				return errors.New("set_node_model model name too long")
			}
		case RouterActionSetNodeSession:
			if err := validateNodeAdminAction(brief, action); err != nil {
				return err
			}
			if strings.TrimSpace(action.BoundSessionKey) == "" {
				return errors.New("set_node_session session_key required")
			}
			binds := 0
			for _, other := range actions {
				if other.Kind == RouterActionSetNodeSession {
					binds++
				}
			}
			if binds > 1 {
				return errors.New("at most one set_node_session per turn")
			}
		case RouterActionSkipNode:
			if err := validateNodeAdminAction(brief, action); err != nil {
				return err
			}
		case RouterActionPatchRun:
			if brief == nil || brief.LatestRun == nil {
				return errors.New("patch_run requires a current run")
			}
			if strings.TrimSpace(action.RunID) == "" || action.RunID != brief.LatestRun.ID {
				return fmt.Errorf("patch_run run_id %q does not match the current run %q", action.RunID, brief.LatestRun.ID)
			}
			if action.Patch == nil || len(action.Patch.Operations) == 0 {
				return errors.New("patch_run requires a non-empty patch")
			}
			if _, err := strconv.Atoi(strings.TrimSpace(action.Patch.BaseRevision)); err != nil {
				return errors.New("patch_run base_revision must be the run revision integer")
			}
		case RouterActionRetryNode, RouterActionNotifyUser, RouterActionResumeRun, RouterActionEscalate,
			RouterActionRetryDirect, RouterActionCancelNode, RouterActionCancelRun, RouterActionCancelTask:
			// 细节（可重试性、预算、节点归属）在 validateSupervisionActions 里，
			// 它需要 config 里的预算值。
		default:
			return fmt.Errorf("invalid action kind %q", action.Kind)
		}
	}
	if says > config.MaxSay {
		return fmt.Errorf("too many say actions: %d > %d", says, config.MaxSay)
	}
	if totalBytes > config.MaxBytes {
		return fmt.Errorf("actions exceed %d bytes: %d", config.MaxBytes, totalBytes)
	}
	if executions > 1 {
		return errors.New("at most one execution action per turn")
	}
	if completions > 1 {
		return errors.New("at most one complete_task per turn")
	}
	// 收尾与开工互斥：同一轮既开新执行又宣告完成，等于把没跑完的部分留在了
	// 已收尾的任务后面。
	if completions > 0 && executions > 0 {
		return errors.New("complete_task cannot be combined with an execution action")
	}
	// repoint 会关掉 agent pool：同一轮既搬会话又开工/收尾，等于让新启的回合
	// 跑在一个正在被换掉的目录上。
	if repoints > 1 {
		return errors.New("at most one repoint_session per turn")
	}
	if repoints > 0 && executions > 0 {
		return errors.New("repoint_session cannot be combined with an execution action")
	}
	if repoints > 0 && completions > 0 {
		return errors.New("repoint_session cannot be combined with complete_task")
	}
	if renames > 1 {
		return errors.New("at most one rename_task per turn")
	}
	if err := validateSupervisionActions(brief, actions, config); err != nil {
		return err
	}
	if brief != nil && brief.ActiveExecution != nil {
		for _, action := range actions {
			if action.Kind == RouterActionRunWorkflow || action.Kind == RouterActionMessageAgent {
				return fmt.Errorf("%s is not allowed while an execution is active", action.Kind)
			}
			// waiting_user 的任务同样挂着 ActiveExecution，只是 CurrentNodes 为空；
			// 只有真的有节点在跑时答复才和「先等这一轮结束」冲突。
			if action.Kind == RouterActionAnswerWaiting && len(brief.ActiveExecution.CurrentNodes) > 0 {
				return fmt.Errorf("%s is not allowed while a node is still running", action.Kind)
			}
			// 还有节点在跑就不许收尾：没跑完的活不能挂在已完成的结论后面。
			if action.Kind == RouterActionComplete && len(brief.ActiveExecution.CurrentNodes) > 0 {
				return fmt.Errorf("%s is not allowed while a node is still running", action.Kind)
			}
		}
	}
	return nil
}

// validateNodeAdminAction 在 apply 前再判一次节点级动作：卡片是当轮快照，
// 工具到 apply 之间状态可能已经变了（节点跑起来了 / 已经被取消），所以这里按
// brief 重新取卡片、重新要求同一个动作仍然可用。
func validateNodeAdminAction(brief *SituationBrief, action RouterAction) error {
	if brief == nil || brief.LatestRun == nil || len(brief.LatestRun.Nodes) == 0 {
		return fmt.Errorf("%s needs node cards: 这一轮没有进行中的 Run", action.Kind)
	}
	nodeID := strings.TrimSpace(action.NodeID)
	if nodeID == "" {
		return fmt.Errorf("%s: node_id required", action.Kind)
	}
	for _, card := range brief.LatestRun.Nodes {
		if card.NodeID != nodeID {
			continue
		}
		return requireNodeAction(card, string(action.Kind))
	}
	return fmt.Errorf("%s: unknown node %q", action.Kind, nodeID)
}

// errRouterEmptyDecision marks a model turn that produced no decision at all:
// zero write-tool calls and no visible final text. Treating it as a deliberate
// silence would hide the user's message behind a placeholder, so callers must
// fall back to the legacy path the same way they do for model failures.
var errRouterEmptyDecision = errors.New("router produced no decision: empty final text and no tool calls")

// synthesizeActions 处理「模型只说了话、没调写入工具」的情况：非空最终文本
// 合成为 say(chat)。空文本说明这一轮没有任何决策——既没有工具调用，也没有可
// 转述的话，返回错误由调用方回落旧路径；silent 只能来自显式的 router_silent 工具。
func synthesizeActions(actions []RouterAction, finalText string) ([]RouterAction, bool, error) {
	if len(actions) > 0 {
		return actions, false, nil
	}
	text := strings.TrimSpace(finalText)
	if text == "" {
		return nil, false, errRouterEmptyDecision
	}
	return []RouterAction{{Kind: RouterActionSay, Body: text, Purpose: "chat", Seq: 0}}, true, nil
}
