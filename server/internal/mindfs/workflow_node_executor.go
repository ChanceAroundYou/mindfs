package mindfs

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// WorkflowNodeOutcome is the agent's explicit report for one RunflowNode. A nil
// transport error alone never implies completion: "silent" and "blocked" must
// stay distinguishable so the driver never advances on a guess.
type WorkflowNodeOutcome string

const (
	WorkflowNodeDone    WorkflowNodeOutcome = "done"
	WorkflowNodeBlocked WorkflowNodeOutcome = "blocked"
	WorkflowNodeSilent  WorkflowNodeOutcome = "silent"
	WorkflowNodeUnknown WorkflowNodeOutcome = "unknown"
)

// WorkflowNodeExecution is everything the app adapter needs to run one workflow
// node. It deliberately carries RunflowNode identity instead of a StageRun: workflow
// execution must never dual-write the legacy stage tables.
type WorkflowNodeExecution struct {
	// DeliveryID is stable across retries of a queued instruction; empty for ordinary turns.
	DeliveryID      string
	RootID          string
	RuntimeRootPath string
	Task            Task
	Run             *Runflow
	Node            WorkflowNode
	RunflowNode     RunflowNode
	// SessionStrategy 是这次执行用的首次会话策略（new_session / specified_session）。
	// 只在节点还没绑定会话时决定新建还是绑指定的那条；已有绑定就用当前会话。
	SessionStrategy SessionStrategy
	// SpecifiedSessionKey 是 specified_session 指名的已有会话，其余策略下为空。
	SpecifiedSessionKey string
	// SpecifiedSessionOptional 表示这个指定会话只是「有就用」：指向的会话已经
	// 不存在时新建一条，而不是让整轮失败。内置单节点 Workflow（普通留言）并入
	// 任务主会话时带它 —— 主会话被删不该让任务彻底不能留言。用户图里的
	// specified_session 不带它：指名一条不存在的会话必须显式失败。
	SpecifiedSessionOptional bool
	// BoundSessionKey 是显式 session_id 绑定（节点 params.session_binding）：
	// 适配器层校验会话存在并复用它；不存在显式拒绝，不静默新建。
	BoundSessionKey string
	Prompt          string
	// UserInput 是触发本次 Run 的用户留言（{previous_input} 的解析结果）。
	// 它只用于给这条节点会话起一个能区分轮次的名字 —— 同一条任务每开一轮
	// 就是一个新会话，名字全一样时用户在会话列表里分不出谁是谁。
	UserInput string
	// Profile 是 prepare 解析好的执行档（节点 params > workflow defaults.model >
	// 常规 Worker 缺省档）。适配层直接用它，避免运行期再各自解释一遍层级。
	Profile WorkflowNodeAgentProfile
}

// WorkflowNodeAgentProfile is the per-node agent selection. Workflow nodes pick
// agent/harness/model independently from legacy StageTemplate.
type WorkflowNodeAgentProfile struct {
	Agent       string
	Model       string
	Mode        string
	Effort      string
	FastService string
	PlanMode    bool
}

// workflowAgentDefault 是节点没选 Connector 时的全局默认。它必须和 harness 默认
// 同步给出：会话层的建会话与按轮选 agent 都对空值 fail closed（"agent required"），
// 所以「留空交给下游默认」在这里不成立 —— 内置单节点图的 agent 是运行参数，用户
// 不在输入栏选就是空（a4f92188 之后普通留言都走这张图，节点 70ms 内全数失败）。
const workflowAgentDefault = "claude"

// WorkflowNodeAgentProfileOf reads the node params. Missing connector/model stay
// empty here so the shared global defaults below apply; an invalid type fails
// closed by ignoring that param (the adapter validates the final agent name).
func WorkflowNodeAgentProfileOf(node WorkflowNode) WorkflowNodeAgentProfile {
	str := func(key string) string {
		v, _ := node.Params[key].(string)
		return strings.TrimSpace(v)
	}
	p := WorkflowNodeAgentProfile{
		Agent:       str("agent"),
		Model:       normalizeTaskModel(str("model")),
		Mode:        str("mode"),
		Effort:      str("effort"),
		FastService: str("fast_service"),
	}
	if p.Agent == "" {
		p.Agent = workflowAgentDefault
	}
	if isWorkflowHarnessDefault(p.Model) {
		p.Model = workflowModelDefault
	}
	if plan, ok := node.Params["plan_mode"].(bool); ok {
		p.PlanMode = plan
	}
	return p
}

// WorkflowNodeResult is the adapter's answer. SessionKey is always the session
// the turn really used; Output is filled by the Router result normalizer from
// the worker's natural-language reply (summary plus any condition fields).
type WorkflowNodeResult struct {
	Outcome    WorkflowNodeOutcome
	SessionKey string
	Output     map[string]any
	Reason     string
	StartedAt  time.Time
	FinishedAt time.Time
}

// WorkflowNodeRunner is the execution port for Agent nodes. The legacy Runner
// stays untouched; app wiring implements this one with the agent pool/session.
type WorkflowNodeRunner interface {
	EnsureWorkflowNodeSession(ctx context.Context, exec WorkflowNodeExecution) (string, error)
	RunWorkflowNode(ctx context.Context, exec WorkflowNodeExecution) (WorkflowNodeResult, error)
}

// WorkflowNodeSessionStrategy 解析节点的首次会话策略（见 workflow_session_strategy.go）。
//
// 独立工作区节点一律落 new_session，忽略 specified_session：agent 池里的 CLI 进程
// 在会话打开那一刻就固定了 cwd（隔离实例 7434 实测），绑到一条在任务树里打开的
// 会话会让独立节点照样在任务树里干活 —— 独立树空转、合并无可合并。
func WorkflowNodeSessionStrategy(node WorkflowNode) (SessionStrategy, string, error) {
	strategy, key, err := ParseSessionStrategy(node)
	if err != nil {
		return "", "", err
	}
	if WorkflowNodeWorkspaceOf(node).Independent {
		return SessionStrategyNew, "", nil
	}
	return strategy, key, nil
}

// WorkflowNodePrompt returns the configured node prompt. Workflow agent nodes
// have no legacy stage template, so an empty prompt is a configuration error,
// not an empty turn.
func WorkflowNodePrompt(node WorkflowNode) (string, error) {
	raw, _ := node.Params["prompt"].(string)
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", fmt.Errorf("workflow agent node %q requires params.prompt", node.ID)
	}
	return p, nil
}

// WorkflowPromptPlaceholders are the substitutions an agent node may use in
// params.prompt. They deliberately reuse the legacy stage template names: the
// built-in workflows ship `{"prompt":"{previous_input}"}`, and one placeholder
// must never mean two things depending on which execution path ran it.
// 节点间上下文不再走占位符：运行时隐式注入上游摘要，结构化字段用 params.context_in
// 选择（见 workflow_node_context.go）。
var WorkflowPromptPlaceholders = []string{"previous_input", "task_initial_input", "task_number"}

// workflowPromptPlaceholderReason 说明某个占位符为什么解析不出来。
func workflowPromptPlaceholderReason(key string) string {
	return "该任务没有可用的用户输入"
}

// resolveWorkflowNodePrompt substitutes the placeholders in one agent node's
// prompt. Without this the built-in workflows sent the literal string
// `{previous_input}` to the agent — the user's message never reached the turn.
//
// A placeholder that cannot be resolved is a hard error: sending the raw
// `{previous_input}` text is worse than failing, because the agent answers
// something plausible about a task it never saw.
//
// strictParameterGuard 只对 ad-hoc Run 为 true：已发布版本的 Run 在创建点已经
// fail-closed 绑定完全部 {param.*}，执行期残留的占位符只可能来自用户内容或
// 上游产出，是内容而非模板，不再扫描。
func resolveWorkflowNodePrompt(node WorkflowNode, prompt string, values map[string]string, strictParameterGuard bool) (string, error) {
	// 替换是纯字符串替换，空值会把占位符「悄悄抹掉」，留下一条没有需求的空
	// prompt。所以先按空值判定失败，再替换。
	for _, key := range WorkflowPromptPlaceholders {
		if strings.Contains(prompt, "{"+key+"}") && strings.TrimSpace(values[key]) == "" {
			return "", fmt.Errorf("workflow agent node %q 的 {%s} 无法解析：%s", node.ID, key, workflowPromptPlaceholderReason(key))
		}
	}
	// ad-hoc Run 没有经过 Run 创建点的绑定，图里任何 {param.*} 都是未解析的模板
	// 残留，必须在外部 Agent 回合前 fail closed。畸形片段单独措辞，避免和
	// 「参数没绑上值」混为一谈。
	if strictParameterGuard {
		if token, malformed := workflowUnresolvedParameterPlaceholder(prompt); token != "" {
			if malformed {
				return "", fmt.Errorf("workflow agent node %q 的 %s 无法解析：畸形工作流参数占位符", node.ID, token)
			}
			return "", fmt.Errorf("workflow agent node %q 的 %s 无法解析：工作流参数未绑定", node.ID, token)
		}
	}
	return RenderPrompt(prompt, values), nil
}

// WorkflowPromptValues builds the placeholder values for a workflow run.
//
// previous_input is the user activity that triggered the run (run.ActivityID).
// Runs started without a user message (agent_auto / scheduled) fall back to the
// task's most recent user input, which is what "the input this node works on"
// means for them. task_initial_input is the task's first user input — same
// split as the legacy promptValues.
func WorkflowPromptValues(ctx context.Context, store *TaskStore, run *Runflow, task Task) map[string]string {
	values := map[string]string{
		"previous_input":     "",
		"task_initial_input": "",
		"task_number":        strconv.Itoa(task.TaskNumber),
	}
	if store == nil {
		return values
	}
	activities, err := NewActivityStore(store.db).List(ctx, task.ID)
	if err != nil {
		// 取不到活动流时保持空值：调用方会把未解析的占位符变成显式错误，
		// 而不是静默把字面量发给 agent。
		return values
	}
	triggerID := strings.TrimSpace(run.ActivityID)
	triggerBody := ""
	lastBody := ""
	if first, found, err := ordinaryUserMessage(ctx, store.db, task.ID); err == nil && found {
		values["task_initial_input"], lastBody = first.Body, first.Body
		if triggerID == first.ID {
			triggerBody = first.Body
		}
	}
	for _, activity := range activities {
		if activity == nil || !isUserInputActivity(activity) {
			continue
		}
		body := strings.TrimSpace(activity.Body)
		if body == "" {
			continue
		}
		if values["task_initial_input"] == "" {
			values["task_initial_input"] = body
		}
		lastBody = body
		if triggerID != "" && activity.ID == triggerID {
			triggerBody = body
		}
	}
	// 触发它的那条留言优先；run 不是留言触发（agent_auto / scheduled）时用
	// 最近一条用户输入。
	values["previous_input"] = lastBody
	if triggerBody != "" {
		values["previous_input"] = triggerBody
	}
	return values
}

// isUserInputActivity: 只有用户自己写下的话才算「输入」。系统事件与 agent 回复
// 混进来会让 {previous_input} 变成上一条提示音或 agent 自己的答案。
func isUserInputActivity(activity *TaskActivity) bool {
	if activity.Role == RoleUser {
		return true
	}
	return activity.Type == ActivityTypeUserMessage || activity.Type == ActivityTypeUserComment
}

// runflowIsAdhoc 判断 Run 是否没有经过发布版本的参数绑定：nil、没有
// Version、或 adhoc: 前缀的临时图都算 ad-hoc，执行期仍需严格扫描 {param.*}。
// 非空且非 adhoc 的 Version 一律视为「创建点已 fail-closed 绑定」，即使版本
// 记录后来被删除、控制面不可用，也不回到严格扫描。
func runflowIsAdhoc(run *Runflow) bool {
	if run == nil {
		return true
	}
	version := strings.TrimSpace(run.Version)
	return version == "" || strings.HasPrefix(version, "adhoc:")
}

// PrepareWorkflowNode validates the node, resolves its session and returns the
// execution context. The workflow attempt executor calls this before the
// external turn so the RunflowNode's session binding can be committed first.
func (s *Service) PrepareWorkflowNode(ctx context.Context, store *TaskStore, run *Runflow, node WorkflowNode, runflowNode RunflowNode) (WorkflowNodeExecution, error) {
	return s.prepareWorkflowNodeAt(ctx, store, run, node, runflowNode, "")
}

// prepareWorkflowNodeAt is PrepareWorkflowNode with an explicit physical root.
// RunWorkflowNodeAttempt passes the workspace resolved by
// PrepareWorkflowNodeWorktree (independent tree or shared Task tree); one-shot
// callers leave runtimeRoot empty and keep the historical Task.WorktreePath.
func (s *Service) prepareWorkflowNodeAt(ctx context.Context, store *TaskStore, run *Runflow, node WorkflowNode, runflowNode RunflowNode, runtimeRoot string) (WorkflowNodeExecution, error) {
	if s == nil || store == nil || run == nil {
		return WorkflowNodeExecution{}, errors.New("workflow service, store and run required")
	}
	// Task 10：先按节点在 DAG 里的角色授权，任何 claim/workspace/session/外部
	// 回合之前失败，越权者不留下副作用。Agent 节点是 Teammate；把人审门当
	// 节点执行是 Leader 的越权，fail closed 并把结构化拒绝理由带出去。
	if err := authorizeWorkflowNodeDispatch(node, runflowNode); err != nil {
		return WorkflowNodeExecution{}, err
	}
	if node.Kind != NodeKindAgent {
		return WorkflowNodeExecution{}, fmt.Errorf("node %q is %s, not agent", node.ID, node.Kind)
	}
	runner := s.workflowNodeRunner()
	if runner == nil {
		return WorkflowNodeExecution{}, errors.New("workflow node runner not configured")
	}
	if runflowNode.RunID != run.ID || runflowNode.NodeID != node.ID {
		return WorkflowNodeExecution{}, fmt.Errorf("node run %s does not belong to run/node %s/%s", runflowNode.ID, run.ID, node.ID)
	}
	// 空 prompt 是配置错误，必须在碰 store 之前判掉：调用方（含测试）可能只
	// 想验证这条校验，传进来的 store 未必可用。
	rawPrompt, err := WorkflowNodePrompt(node)
	if err != nil {
		return WorkflowNodeExecution{}, err
	}
	task, err := store.GetTask(ctx, run.TaskID)
	if err != nil {
		return WorkflowNodeExecution{}, err
	}
	values := WorkflowPromptValues(ctx, store, run, task)
	// 已发布版本的 Run 在创建点已 fail-closed 绑定完全部 {param.*}，执行期不再
	// 扫描（也不查控制面 store）：残留占位符是内容。ad-hoc Run 没有绑定步骤，
	// 仍需严格守卫。
	var prompt string
	if run.WorkflowID == WorkflowBuiltInID && run.ID == routeLaunchRunID("ordinary:"+task.ID, 0) {
		// User text can itself contain placeholders or literal JSON. It must
		// never be evaluated a second time as workflow template syntax.
		original, found, readErr := ordinaryUserMessage(ctx, store.db, task.ID)
		if readErr != nil || !found || original.ID != run.ActivityID {
			return WorkflowNodeExecution{}, errors.New("ordinary worker input unavailable")
		}
		prompt = original.Body
	} else {
		prompt, err = resolveWorkflowNodePrompt(node, rawPrompt, values, runflowIsAdhoc(run))
		if err != nil {
			return WorkflowNodeExecution{}, err
		}
	}
	prompt = withUserAnswerPrompt(ctx, store, runflowNode, prompt)
	prompt = withPrevAttemptPrompt(ctx, store, runflowNode, prompt)
	// 节点间上下文由运行时隐式注入：默认直接上游摘要，context_in 可选结构化字段。
	prompt = withWorkflowNodeContext(ctx, store, run, node, runflowNode, prompt)
	// The manager's current-generation instruction comes last so stale workflow
	// plans and prior progress cannot be mistaken for the current directive.
	prompt, err = withProjectCorrectionForExecution(ctx, store, runflowNode, prompt)
	if err != nil {
		return WorkflowNodeExecution{}, err
	}
	rootPath := strings.TrimSpace(runtimeRoot)
	if rootPath == "" {
		rootPath = strings.TrimSpace(task.WorktreePath)
	}
	binding, err := ParseSessionBinding(node)
	if err != nil {
		return WorkflowNodeExecution{}, err
	}
	// 独立树节点的会话不能跨 workspace 复用，绑定让位给工作区安全。
	if WorkflowNodeWorkspaceOf(node).Independent {
		binding = SessionBinding{}
	}
	boundSessionKey := effectiveWorkflowBoundSessionKey(binding, runflowNode)
	strategy, specifiedKey, err := effectiveWorkflowSessionStrategy(node, binding, runflowNode)
	if err != nil {
		return WorkflowNodeExecution{}, err
	}
	optionalSpecified := false
	// 独立 worktree 的会话不能跨 workspace 复用（上面 binding 已让位给工作区安全），
	// 并进主会话同样不能把它拽回任务树里那条对话。
	if joined, key, ok := builtinMainSessionJoin(run, task, runflowNode); ok && !WorkflowNodeWorkspaceOf(node).Independent {
		strategy, specifiedKey, optionalSpecified = joined, key, true
	}
	exec := WorkflowNodeExecution{
		RootID:                   task.RootID,
		RuntimeRootPath:          rootPath,
		Task:                     task,
		Run:                      run,
		Node:                     node,
		RunflowNode:              runflowNode,
		SessionStrategy:          strategy,
		SpecifiedSessionKey:      specifiedKey,
		SpecifiedSessionOptional: optionalSpecified,
		BoundSessionKey:          boundSessionKey,
		Prompt:                   prompt,
		UserInput:                values["previous_input"],
		// 层级只在这里解释一次：节点 params.model > workflow defaults.model >
		// 常规 Worker 缺省档。
		//
		// Task 9：行上冻结了 Connector 时必须按行执行 —— 能力回退选出来的
		// codex 不能被节点原始 profile 里的 claude 覆盖回去。
		Profile: frozenExecutionProfile(run.Graph.AgentProfileFor(node), runflowNode),
	}
	// 首次会话策略只有两种取值（plan §8.1），到这里已经解析完；剩下的是「有
	// 绑定的会话就继续它」，由 runner 按 RunflowNode.SessionKey 判定（§8.2）。
	// 多节点共享一条会话不再是策略，而是各自 specified_session 到同一个 key。
	sessionKey, err := runner.EnsureWorkflowNodeSession(ctx, exec)
	if err != nil {
		return WorkflowNodeExecution{}, err
	}
	exec.RunflowNode.SessionKey = strings.TrimSpace(sessionKey)
	// 首个可运行节点的实际会话建立 Task 主会话；已建立后不覆盖——节点显式
	// 选新会话不动主会话，只有 Router/Service 显式变更才移动它。
	if err := store.EnsureTaskMainSession(ctx, task.ID, exec.RunflowNode.SessionKey); err != nil {
		return WorkflowNodeExecution{}, err
	}
	return exec, nil
}

// withUserAnswerPrompt 把「用户答复」拼进这一次尝试的 prompt。
//
// 只有带答复的尝试才有这一段：AnswerWaitingWorkflowNode 把答复写进
// RunflowNode.Input["user_answer"]，普通首次执行/重试的 Input 里没有这个键，prompt
// 与改造前逐字一致。
//
// 之所以拼在 prompt 里而不是另发一条留言：节点重跑走的是既有生命周期
// （worktree → 单回合 → envelope → 终态），留言通道只在**回合结束时**被消费，
// 停住的节点根本走不到那里。
func withUserAnswerPrompt(ctx context.Context, store *TaskStore, runflowNode RunflowNode, prompt string) string {
	answer, _ := runflowNode.Input["user_answer"].(string)
	answer = strings.TrimSpace(answer)
	if answer == "" {
		return prompt
	}
	// Legacy repairs are handled by withProjectCorrectionForExecution, which
	// validates their durable generation receipt. They are never user answers.
	if runflowNode.Input["user_answer_activity_id"] == routerNodeAnswerPrefix+"project-repair" {
		return prompt
	}
	var b strings.Builder
	b.WriteString(prompt)
	if isRouterNodeAnswer(runflowNode.Input) {
		return prompt + "\n\n## Router 答复（非用户授权）\n" + answer + "\n请基于这个答复继续完成本节点。"
	}
	b.WriteString("\n\n## 用户答复\n")
	if question, _ := runflowNode.Input["answered_question"].(string); question != "" {
		b.WriteString("你上一次在这个节点停下来向用户提了问题：\n> " + strings.ReplaceAll(truncateRouterText(question, 600), "\n", "\n> ") + "\n\n")
	}
	b.WriteString("用户现在答复：\n")
	b.WriteString(answer)
	b.WriteString("\n\n请基于这个答复继续完成本节点，不要重复已经做完的部分。")
	return b.String()
}

// withPrevAttemptPrompt 把「上一个尝试实际做到哪了」拼进这一次尝试的 prompt。
// 数据由 RetryWorkflowNode 在重排唯一节点行时确定性生成并写进
// Input["prev_attempt_progress"]（前会话转录尾部 + 最近工具调用 + 在途工具），
// 不是 Router 自由文本。没有这段时 prompt 与改造前逐字一致；段头短语已在
// prompt 中出现（重放）则不重复拼——带答复的尝试里 withUserAnswerPrompt 的
// 「停下来向用户提了问题」是另一段，两段并存。
func withPrevAttemptPrompt(ctx context.Context, store *TaskStore, runflowNode RunflowNode, prompt string) string {
	progress, _ := runflowNode.Input["prev_attempt_progress"].(string)
	progress = strings.TrimSpace(progress)
	if progress == "" || strings.Contains(prompt, "## 上一次尝试的进度") {
		return prompt
	}
	var b strings.Builder
	b.WriteString(prompt)
	b.WriteString("\n\n## 上一次尝试的进度\n上一个尝试在这个节点上实际做到的（由系统从其会话生成，不是你的猜测）：\n")
	b.WriteString(progress)
	b.WriteString("\n\n基于上面这些继续，不要重复已经做完的部分；如果上面显示某个长跑动作还在进行，先确认它而不是重新启动。")
	return b.String()
}

// RunPreparedWorkflowNode runs one prepared turn. It does not persist state;
// the attempt executor owns the lifecycle around it.
func (s *Service) RunPreparedWorkflowNode(ctx context.Context, exec WorkflowNodeExecution) (WorkflowNodeResult, error) {
	runner := s.workflowNodeRunner()
	if runner == nil {
		return WorkflowNodeResult{}, errors.New("workflow node runner not configured")
	}
	if err := claimGrantDispatch(ctx, exec.RunflowNode.ID); err != nil {
		return WorkflowNodeResult{}, err
	}
	result, err := runner.RunWorkflowNode(ctx, exec)
	if err != nil {
		return WorkflowNodeResult{}, err
	}
	// 会话是 Ensure 阶段定下的；adapter 没回报时用这里的值补上，RunflowNode 落库
	// 不能因为适配层漏填就丢掉 session 归属。
	if strings.TrimSpace(result.SessionKey) == "" {
		result.SessionKey = exec.RunflowNode.SessionKey
	}
	return result, nil
}

// StartWorkflowNode is prepare+run for callers that only need a one-shot turn.
// Lifecycle-owning callers (RunWorkflowNodeAttempt) use the halves so session
// binding is persisted before the external turn starts.
func (s *Service) StartWorkflowNode(ctx context.Context, store *TaskStore, run *Runflow, node WorkflowNode, runflowNode RunflowNode) (WorkflowNodeResult, error) {
	exec, err := s.PrepareWorkflowNode(ctx, store, run, node, runflowNode)
	if err != nil {
		return WorkflowNodeResult{}, err
	}
	return s.RunPreparedWorkflowNode(ctx, exec)
}

func (s *Service) workflowNodeRunner() WorkflowNodeRunner {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.WorkflowNodeRunnerPort
}
