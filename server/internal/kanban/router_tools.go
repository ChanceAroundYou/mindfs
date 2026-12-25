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
	mu            sync.Mutex
	config        RouterConfig
	actions       []RouterAction
	err           error
	replyScope    routerReplyScope
	replyScopeSet bool
}

func newRouterTurnCollector(config RouterConfig) *routerTurnCollector {
	return &routerTurnCollector{config: config.Normalized()}
}

func (c *routerTurnCollector) setReplyScope(scope routerReplyScope) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.replyScope = scope
	c.replyScopeSet = scope.valid()
	c.mu.Unlock()
}

func (c *routerTurnCollector) replyScopeValue() (routerReplyScope, bool) {
	if c == nil {
		return routerReplyScope{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.replyScope, c.replyScopeSet && c.replyScope.valid()
}

func (c *routerTurnCollector) record(action RouterAction) (RouterAction, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.recordLocked(action, false)
}

func (c *routerTurnCollector) recordLocked(action RouterAction, start bool) (RouterAction, error) {
	if c.err != nil {
		return RouterAction{}, c.err
	}
	// 完全相同的动作只记录一次：既避免重复落库/重复执行，也避免模型的
	// 同义重试撞上 ask_user 等单动作形状约束而被整轮拒绝。
	if key, ok := routerActionIdentityKey(action); ok {
		for _, existing := range c.actions {
			existingKey, existingOK := routerActionIdentityKey(existing)
			if existingOK && existingKey == key {
				return existing, nil
			}
		}
	}
	// router_start_runflow 的两种启动方式占用同一任务的活动运行槽。
	// 完全相同的重试已在上面返回；拒绝冲突调用不影响已记录的动作。
	if start {
		for _, prior := range c.actions {
			if prior.Kind == RouterActionRunWorkflow || (prior.Kind == RouterActionMessageAgent && prior.NodeID == "") {
				return RouterAction{}, fmt.Errorf("router_start_runflow 已记录启动动作 seq=%d，本次未记录；请等待执行结果", prior.Seq)
			}
		}
	}
	// 形状冲突在工具调用时就拒绝，让模型在同一回合内改口。等到回合结束再
	// 整轮 rejected，模型已经没有机会补发被丢掉的执行动作（#158 现场：用户
	// 看到 say 文本，实际什么都没发生）。
	if err := c.checkSingleTurnShape(action); err != nil {
		return RouterAction{}, err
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
		if len(action.Answers) > 0 {
			return errors.New("ask_user cannot answer a question; only the user answers Router questions")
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
			if existing.Kind == RouterActionAskUser {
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
	ensureCollectorReplyScope(e.collector, e.brief)
	recorded, err := e.collector.record(action)
	e.recordReply(action, recorded, err)
	return recordedActionResponse(recorded, err)
}

func (e *routerToolEnv) recordStart(action RouterAction) (string, error) {
	c := e.collector
	ensureCollectorReplyScope(c, e.brief)
	c.mu.Lock()
	recorded, err := c.recordLocked(action, true)
	c.mu.Unlock()
	e.recordReply(action, recorded, err)
	return recordedActionResponse(recorded, err)
}

func recordedActionResponse(recorded RouterAction, err error) (string, error) {
	if err != nil {
		return "", err
	}
	response := map[string]any{"status": "recorded", "seq": recorded.Seq, "kind": recorded.Kind}
	if recorded.Kind == RouterActionSendToNode {
		response["delivery"] = "unconfirmed"
		response["note"] = "仅记录投递请求，尚未执行。不得宣称已入队或已送达。"
	}
	raw, _ := json.Marshal(response)
	return string(raw), nil
}

// validateRouterActions 做逐动作与数据完整性校验。返回的错误会让整条决策标
// rejected，而不是只丢坏动作：半套动作比没有动作更危险。
// 流程层面的白名单与动作数量上限已按 2026-12-17 重设计裁决移除（spec：
// 「除禁区外，不用细粒度流程白名单、动作次数限制或重复审批限制 Router 的
// 流程选择」）；这里只保留 task/root 范围、身份、CAS/数据完整性与审批边界。
func validateRouterActions(brief *SituationBrief, actions []RouterAction, config RouterConfig) error {
	if len(actions) == 0 {
		return errors.New("router produced no actions")
	}
	if err := rejectTurnGatedActions(brief, actions); err != nil {
		return err
	}
	totalBytes := 0
	for index, action := range actions {
		if action.Seq != index {
			return fmt.Errorf("action seq %d is not contiguous at index %d", action.Seq, index)
		}
		totalBytes += len(action.Body) + len(action.Question) + len(action.Summary)
		switch action.Kind {
		case RouterActionSay:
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
				if err := validateAskUserActionShape(action); err != nil {
					return err
				}
			}
		case RouterActionRenameTask:
			// 命名是元数据动作，可以和同轮的执行动作共存；名字本身必须站得住，
			// 因为决策落库后可能被重放。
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
		case RouterActionArchiveTask, RouterActionUnarchiveTask:
		// The store checks terminal status at apply time, including complete + archive in one turn.
		case RouterActionFinishWorktree:
			switch action.FinishMode {
			case "begin", "teardown":
			default:
				return fmt.Errorf("invalid finish_mode %q", action.FinishMode)
			}
		case RouterActionSessionMaintenance:
			switch action.MaintenanceAction {
			case "clean_locks":
			case "strip_images", "purge_empty", "rescue", "restore":
				if strings.TrimSpace(action.SessionKey) == "" {
					return fmt.Errorf("%s requires session_key", action.Kind)
				}
				if action.MaintenanceAction != "strip_images" && !action.Confirm {
					return fmt.Errorf("%s requires confirm:true", action.MaintenanceAction)
				}
			default:
				return fmt.Errorf("invalid maintenance_action %q", action.MaintenanceAction)
			}
		case RouterActionRepointSession:
			if strings.TrimSpace(action.SessionKey) == "" {
				return fmt.Errorf("%s requires session_key", action.Kind)
			}
			// target_path 不在这里判存在/绝对/目录：决策可能在重启后重放，
			// 文件系统状态会变；校验统一放在 usecase.RepointSession。
		case RouterActionRunWorkflow:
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
			// 运行期事件 brief 不带 workflow 目录（T8 有意置空），这里不按目录
			// 拒绝；事件回合开新执行已按 2026-12-17 裁决放行（白名单移除），
			// 条目不存在由 apply 层如实报错。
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
		case RouterActionRequestWorkflowSave:
			// 另存只落一张待批准卡，不写目录也不动 Run：请求的全部实质（来源
			// Runflow、revision、图摘要、去运行时绑定的模板）由 apply 层按任务
			// 当前 run 派生并钉进卡片，决策本身不携带可校验的图或版本；run 缺失
			// 时卡片直接落失败原因（RequestWorkflowSave）。
		case RouterActionMessageAgent:
			if strings.TrimSpace(action.Body) == "" {
				return fmt.Errorf("%s body required", action.Kind)
			}
		case RouterActionAnswerWaiting:
			if strings.TrimSpace(action.AskID) != "" {
				if len(action.Answers) == 0 {
					return fmt.Errorf("%s answers required for ask %s", action.Kind, action.AskID)
				}
			} else if strings.TrimSpace(action.Body) == "" {
				return fmt.Errorf("%s body required", action.Kind)
			}
		case RouterActionComplete:
			if strings.TrimSpace(action.Summary) == "" {
				return errors.New("complete_task summary required")
			}
			// Router 自己的提问只能由用户回答；任务带着未回答的问题收口会把问题
			// 悬空在终态任务里，因此必须先等用户回答。
			if brief != nil && brief.PendingQuestion != nil {
				return fmt.Errorf("complete_task is blocked by pending question %s; wait for the user", brief.PendingQuestion.AskID)
			}
			// 已经收过尾的任务没有「再做一轮」的余地；再补一次只会覆盖原结论。
			switch brief.Task.Status {
			case StatusSuccess, StatusCancelled:
				return fmt.Errorf("complete_task is not allowed on a %s task", brief.Task.Status)
			}
		case RouterActionRecordAcceptance:
			if _, err := normalizeAcceptanceItems(action.Items); err != nil {
				return err
			}
			switch brief.Task.Status {
			case StatusSuccess, StatusCancelled:
				return fmt.Errorf("record_acceptance is not allowed on a %s task", brief.Task.Status)
			}
		case RouterActionInterruptNode:
			// 目标与状态校验在 validateSupervisionActions / 工具层。
		case RouterActionSendToNode:
			if strings.TrimSpace(action.Body) == "" {
				return errors.New("send_to_node body required")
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
			if err := validateSetNodeSessionAction(brief, action, actions); err != nil {
				return err
			}
		case RouterActionSkipNode:
			if err := validateNodeAdminAction(brief, action); err != nil {
				return err
			}
		case RouterActionPatchRun:
			run := routerBriefActionRun(brief)
			if run == nil {
				return errors.New("patch_run requires a current run")
			}
			if strings.TrimSpace(action.RunID) == "" || action.RunID != run.ID {
				return fmt.Errorf("patch_run run_id %q does not match the current run %q", action.RunID, run.ID)
			}
			if action.Patch == nil || len(action.Patch.Operations) == 0 {
				return errors.New("patch_run requires a non-empty patch")
			}
			if _, err := strconv.Atoi(strings.TrimSpace(action.Patch.BaseRevision)); err != nil {
				return errors.New("patch_run base_revision must be the run revision integer")
			}
		case RouterActionRetryNode, RouterActionNotifyUser, RouterActionResumeRun, RouterActionEscalate,
			RouterActionCancelNode, RouterActionCancelRun,
			RouterActionPauseTask, RouterActionRestoreNode,
			RouterActionReconcileNodeState:
			// 细节（可重试性、节点归属）在 validateSupervisionActions 里。
			// withdraw_comment / record_acceptance / session_maintenance /
			// set_node_status / deliver_to_active_run 的工具已按目标工具面（24.3/24.4）
			// 移除，动作种保留为内部词汇；没有工具再产出它们，走到 default 会被如实拒绝。
		default:
			return fmt.Errorf("invalid action kind %q", action.Kind)
		}
	}
	if totalBytes > config.MaxBytes {
		return fmt.Errorf("actions exceed %d bytes: %d", config.MaxBytes, totalBytes)
	}
	if err := validateSupervisionActions(brief, actions, config); err != nil {
		return err
	}
	if brief != nil && brief.ActiveExecution != nil {
		for _, action := range actions {
			if action.Kind == RouterActionRunWorkflow || action.Kind == RouterActionMessageAgent {
				return fmt.Errorf("%s is not allowed while an execution is active", action.Kind)
			}
			// 答复不再因为「有节点在跑」被拒：并行 lane 里一条在跑、其余等答复是
			// 常态。目标节点自己的状态由工具层与 AnswerWaitingWorkflowNode 判，
			// 它们只认 waiting_user 的最新尝试，不会答复到在跑的节点上。
			// 收尾仍然不许：没跑完的活不能挂在已完成的结论后面。
			if action.Kind == RouterActionComplete && len(brief.ActiveExecution.CurrentNodes) > 0 {
				return fmt.Errorf("%s is not allowed while a node is still running", action.Kind)
			}
		}
	}
	return nil
}

// errRouterEmptyDecision marks a model turn that produced no decision at all:
// zero write-tool calls and no visible final text. Treating it as a deliberate
// silence would hide the user's message behind a placeholder, so callers must
// fall back to the legacy path the same way they do for model failures.
var errRouterEmptyDecision = errors.New("router produced no decision: empty final text and no tool calls")

// synthesizeActions 处理「模型只说了话、没调写入工具」的情况：非空最终文本
// 合成为 say(chat)。空文本说明这一轮没有任何决策——既没有工具调用，也没有可
// 转述的话，返回错误由调用方回落旧路径；silent 只能来自显式的 router_stay_silent 工具。
func synthesizeActions(actions []RouterAction, finalText string) ([]RouterAction, bool, error) {
	return synthesizeTurnActions(actions, finalText, RouterReplyTurnUser)
}

func synthesizeTurnActions(actions []RouterAction, finalText string, kind RouterReplyTurnKind) ([]RouterAction, bool, error) {
	if len(actions) > 0 {
		return actions, false, nil
	}
	text := strings.TrimSpace(finalText)
	if text == "" {
		// 运行期事件没有新进展时允许静默收口，不把空输出变失败/空决策循环。
		// 用户与修复回合仍需显式决策，避免把用户消息藏在占位里。
		if kind == RouterReplyTurnEvent {
			return []RouterAction{{Kind: RouterActionSilent, Reason: "事件静默：没有新决策", Synthetic: true}}, true, nil
		}
		return nil, false, errRouterEmptyDecision
	}
	return []RouterAction{{Kind: RouterActionSay, Body: text, Purpose: "chat", Seq: 0, Synthetic: true}}, true, nil
}
