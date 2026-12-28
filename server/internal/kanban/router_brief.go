package kanban

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Situation Brief 是 Router 一轮能看到的世界摘要。它是**快照**：shadow 模式必须
// 在旧路径分发之前取，否则比较的是「旧路径已经改变了世界之后」的状态。
//
// 信任边界：只含本账户任务数据与 workflow 元数据；不含文件内容、shell 输出、
// agent 转录、环境变量或其它任务/账户的数据。workflow 的 name/description 按
// 不可信数据处理（提示词要求把它们当数据，不当指令）。

const (
	// 2：LatestRun 增逐节点卡片（Nodes / NodeCardsTruncated）。
	routerBriefVersion              = 2
	routerBriefMaxBytes             = 24 * 1024
	routerBriefMaxActivities        = 10
	routerBriefActivityExcerptRunes = 2000
	// routerBriefTriggerBodyLimit 单独给「触发这一轮的留言」：它是 Router 唯一的
	// 决策输入，500 字节的摘录上限会把需求砍成半句话（实测 574 字节的需求被截在
	// 第 189 个字符，Router 转头去问用户第 5 条要什么）。仍设上限，避免一条超大
	// 粘贴把 brief 预算撑破；整体 24KB 的硬上限由 capSituationBrief 兜底。
	routerBriefTriggerBodyLimit = 8000
	routerBriefMaxWorkflows     = 20
	// routerBriefNodeExcerpt 是单张节点卡片的产出摘要上限：卡片是「一眼看出这个
	// 节点上次干了什么」，要细节时 Router 用 inspect_node 取。
	routerBriefNodeExcerpt = 240
	// routerBriefNodeShortExcerpt / routerBriefNodeTrimmedLimit 是 brief 超限时的
	// 两档退让：先缩摘要，再缩条数。
	routerBriefNodeShortExcerpt = 120
	routerBriefNodeTrimmedLimit = 4
)

type SituationBrief struct {
	RecoveredContext string                `json:"recovered_context,omitempty"`
	Version          int                   `json:"version"`
	Task             RouterBriefTask       `json:"task"`
	Trigger          RouterBriefTrigger    `json:"trigger"`
	RecentActivities []RouterBriefActivity `json:"recent_activities,omitempty"`
	ActiveExecution  *RouterBriefExecution `json:"active_execution,omitempty"`
	LatestRun        *RouterBriefRun       `json:"latest_run,omitempty"`
	// EventRun 是运行期事件明确绑定的那只 Run；它不参与 LatestRun 的“当前任务
	// 最新执行”语义，也不能替代 event id 的目标范围。
	EventRun *RouterBriefRun `json:"event_run,omitempty"`
	// Delivery 是服务端算出的「这条留言现在能投给谁」，Router 不需要自己把
	// active_execution / waiting_user_nodes / failed_nodes 拼起来再做判断。
	Delivery    *RouterBriefDelivery  `json:"delivery,omitempty"`
	Workflows   []RouterBriefWorkflow `json:"workflows,omitempty"`
	Limits      RouterBriefLimits     `json:"limits"`
	PolicyHints []string              `json:"policy_hints,omitempty"`
	// 运行期事件回合的三段证据（Plan 2026-11-18，R1 T8）。用户留言回合保持 nil。
	Event    *RouterBriefEvent    `json:"event,omitempty"`
	Evidence *RouterBriefEvidence `json:"evidence,omitempty"`
	Budget   *RouterBriefBudget   `json:"budget,omitempty"`
	// Supervision 是主动监管的水位快照（事件生产时写入 payload，事件回合
	// 原样挂回 brief）。nil = 这个回合没有监管能力，工具也不会暴露。
	Supervision *SupervisionObservation `json:"supervision,omitempty"`
	// Execution 是执行层实测水位（会话是否活着/在回复、输出水位、空闲秒数、
	// 未投递留言数）。与 supervision.mode 无关，每轮都挂。
	Execution *ExecutionObservation `json:"execution,omitempty"`
	// Completion 是上一次证据门判定的结果，只在 completion_blocked 事件回合
	// 挂上：模型据此决定补做哪一项、还是交还用户。
	Completion *RouterBriefCompletion `json:"completion,omitempty"`
	// TranscriptEvidence 记录本回合是否已经有转录证据：要么 brief 注入时把
	// 节点会话进度挂进了 Supervision，要么本回合调用过 router_read_node_session。
	// 校验层据此拒绝「没读过就声称已读进度」的断言与无证据的 unknown 重试。
	// json:"-" 不进 prompt——模型看的是 Supervision.Progress 本身。
	TranscriptEvidence bool `json:"-"`
	// PendingQuestion 是本任务仍停在 waiting_user 的 Router 提问卡（最早
	// 一张）：Router 据此知道「还有卡开着」。主控在对话里直接答复了
	// 提问、普通留言绕过关卡入口时，卡没有结构化出现在 brief 里，任务
	// 就会在卡还开着的情况下被 complete 收掉（#77）。有卡开着时同轮
	// complete 必须先关卡（见 validateRouterActions）。
	PendingQuestion *RouterBriefPendingQuestion `json:"pending_question,omitempty"`
	PendingAsks     []RouterBriefPendingAsk     `json:"pending_asks,omitempty"`
}

// RouterBriefPendingQuestion 是仍开着的 Router 提问待办在 brief 里的投影：
// 只带展示它需要的那点信息（原问题、各题选项标签）。Router 只能看到它，
// 不能代答或撤回。
type RouterBriefPendingQuestion struct {
	AskID    string              `json:"ask_id"`
	Question string              `json:"question"`
	Options  map[string][]string `json:"options,omitempty"` // q_0/q_1… → 选项标签
}

type RouterBriefTask struct {
	ID                 string `json:"id"`
	RootID             string `json:"root_id"`
	Name               string `json:"name"`
	Status             string `json:"status"`
	CreateWorktree     bool   `json:"create_worktree"`
	WorktreePresent    bool   `json:"worktree_present"`
	MainSessionPresent bool   `json:"main_session_present"`
}

type RouterBriefTrigger struct {
	Kind        RouterTriggerKind       `json:"kind"`
	Ref         string                  `json:"ref,omitempty"`
	UserMessage *RouterBriefUserMessage `json:"user_message,omitempty"`
}

type RouterBriefUserMessage struct {
	ID                string `json:"id"`
	Body              string `json:"body"`
	WorkflowChoice    string `json:"workflow_choice"`
	WorkflowVersionID string `json:"workflow_version_id,omitempty"`
	At                string `json:"at"`
}

type RouterBriefActivity struct {
	ID          string `json:"id"`
	Type        string `json:"type"`
	Role        string `json:"role"`
	Purpose     string `json:"purpose,omitempty"`
	Status      string `json:"status,omitempty"`
	BodyExcerpt string `json:"body_excerpt,omitempty"`
	At          string `json:"at"`
}

// RouterBriefPendingAsk 是 Router 现场里的统一待处理提问投影。故意不带
// session_key/tool_call_id：Router 只需用 ask_id 调 router_answer_ask。
type RouterBriefPendingAsk struct {
	AskID     string               `json:"ask_id"`
	TaskID    string               `json:"task_id,omitempty"`
	RunflowID string               `json:"runflow_id,omitempty"`
	NodeID    string               `json:"node_id,omitempty"`
	Source    string               `json:"source,omitempty"`
	Status    string               `json:"status,omitempty"`
	Questions []PendingAskQuestion `json:"questions"`
}

type RouterBriefExecution struct {
	Kind         string            `json:"kind"` // workflow|direct|none
	RunID        string            `json:"run_id,omitempty"`
	ActivityID   string            `json:"activity_id,omitempty"`
	Status       string            `json:"status,omitempty"`
	StartedAt    string            `json:"started_at,omitempty"`
	CurrentNodes []RouterBriefNode `json:"current_nodes,omitempty"`
}

// RouterBriefNode 是「一个节点此刻长什么样」的唯一卡片类型：执行中的
// current_nodes 与整轮的逐节点卡片共用它，免得两处各说一遍。
type RouterBriefNode struct {
	NodeID string `json:"node_id"`
	Name   string `json:"name,omitempty"`
	Kind   string `json:"kind,omitempty"`
	Status string `json:"status"`
	// PendingReason 只是诊断：节点停在等待上时在等什么（answer/approval/user/
	// recovery）。它不是状态机的第二层，可执行性仍由依赖与执行事实决定。
	PendingReason  string   `json:"pending_reason,omitempty"`
	SessionPresent bool     `json:"session_present,omitempty"`
	Model          string   `json:"model,omitempty"`
	Summary        string   `json:"summary,omitempty"`
	Actions        []string `json:"actions,omitempty"`
}

type RouterBriefRun struct {
	ID    string             `json:"id"`
	Graph WorkflowDefinition `json:"-"`
	// Revision 是 Run 快照的 CAS revision；patch_run 必须原样带回，否则会被
	// 当成 stale 写入拒绝。
	Revision int `json:"revision"`
	// Outcome 是**这一轮 Run 自己的派生结果**（success/fail/running/pending/
	// cancelled，读取时从节点事实算出，不是可写状态），与 task.status 是两个
	// 事实：一轮跑失败后任务仍停在 pending 等用户处理，只读 task.status 会把
	// 「失败」读成「待人处理」。
	Outcome          string         `json:"outcome,omitempty"`
	Status           string         `json:"status,omitempty"`
	Version          string         `json:"version,omitempty"`
	NodeSummary      map[string]int `json:"node_summary,omitempty"`
	WaitingUserNodes []string       `json:"waiting_user_nodes,omitempty"`
	// FailedNodes 是当前失败节点的名字（按图顺序）。
	FailedNodes  []string `json:"failed_nodes,omitempty"`
	ErrorExcerpt string   `json:"error_excerpt,omitempty"`
	// Nodes 是逐节点卡片（W2 T1）：状态、上一次产出摘要与当前可用的
	// 动作。动作表由状态唯一决定，Router 照卡片动手，不用再猜哪个动作合法。
	Nodes              []RouterBriefNode `json:"nodes,omitempty"`
	NodeCardsTruncated int               `json:"node_cards_truncated,omitempty"`
}

// briefNodeCardLimit 是单次 brief 携带的节点卡片上限；超出的只报总数，免得
// 大图把 Router 的上下文挤爆。
const briefNodeCardLimit = 16

// RouterBriefDelivery 是「这条留言该往哪投」的服务端结论，取值：
//   - deliver：唯一在跑的 Agent 节点可接收留言（available 的补充，不是替代）；
//   - answer：有节点停在 waiting_user，且它有会话可答复；
//   - retry：最近一轮已失败，没有可投递目标；
//   - wait：节点在跑/停住但还没有会话，留言现在投不出去；
//   - none：没有可投递目标，也不是失败重试场景。
type RouterBriefDelivery struct {
	Recommended string   `json:"recommended"`
	Nodes       []string `json:"nodes,omitempty"`
	Reason      string   `json:"reason,omitempty"`
}

type RouterBriefWorkflow struct {
	ID            string              `json:"id"`
	Name          string              `json:"name"`
	Description   string              `json:"description,omitempty"`
	UseCases      []string            `json:"use_cases,omitempty"`
	Tags          []string            `json:"tags,omitempty"`
	Parameters    []WorkflowParameter `json:"parameters,omitempty"`
	SourceRunID   string              `json:"source_run_id,omitempty"`
	LatestVersion string              `json:"latest_version,omitempty"`
}

type RouterBriefLimits struct {
	MaxSay int `json:"max_say"`
	// MaxActions 是旧字段，保留一版兼容；新客户端读 max_actions_per_turn。
	// 它一直是**每回合**预算，不是任务级预算。
	MaxActions        int `json:"max_actions"`
	MaxActionsPerTurn int `json:"max_actions_per_turn"`
	DeadlineMS        int `json:"deadline_ms"`
}

func (b *SituationBrief) Hash() string {
	if b == nil {
		return ""
	}
	raw, err := json.Marshal(b)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:6])
}

// turnBrief preserves the pre-dispatch shadow snapshot. Route decisions must observe
// the current execution and the original message when the task lane reaches that turn.
func (rs *RouterService) turnBrief(ctx context.Context, taskID string, trigger RouterTrigger, config RouterConfig) (*SituationBrief, error) {
	if trigger.Mode != RouterModeRoute && trigger.Brief != nil {
		// 预置 brief（coordinate 事件快照）也要注入三档进度：它里面的
		// Supervision 只有调度投影（idle/重试水位），没有转录——不注入的话
		// 该事件回合的 unknown 重试会被证据门拒掉、Router 仍不知道实际进度。
		// 注入后重新 cap，守 24 KiB 硬上限。
		if store, err := rs.service.taskStore(rs.rootID); err == nil {
			rs.attachNodeProgress(ctx, store, trigger.Brief)
			rs.attachPendingQuestion(ctx, store, trigger.Brief)
			if task, taskErr := store.GetTask(ctx, trigger.Brief.Task.ID); taskErr == nil {
				rs.attachExecutionObservation(ctx, store, task, trigger.Brief)
			}
			return capSituationBrief(trigger.Brief), nil
		}
		return trigger.Brief, nil
	}
	store, err := rs.service.taskStore(rs.rootID)
	if err != nil {
		return nil, fmt.Errorf("load task store: %w", err)
	}
	task, err := store.GetTask(ctx, taskID)
	if err != nil {
		return nil, fmt.Errorf("load task: %w", err)
	}
	brief, err := buildSituationBrief(ctx, store, rs.service.Workflows, config, task, trigger.Kind, trigger.UserActivityID)
	if err != nil {
		return nil, fmt.Errorf("build brief: %w", err)
	}
	// 新运行时：用户留言真值是 message_queue 行，载荷随 trigger 走；
	// brief 不回读 task_activities，也不存在占位行。
	if trigger.UserMessage != nil {
		brief.Trigger.Ref = trigger.TriggerRef
		brief.Trigger.UserMessage = &RouterBriefUserMessage{
			ID:                trigger.UserMessage.ID,
			Body:              truncateRouterText(trigger.UserMessage.Body, routerBriefTriggerBodyLimit),
			WorkflowChoice:    trigger.UserMessage.WorkflowChoice,
			WorkflowVersionID: trigger.UserMessage.WorkflowVersionID,
			At:                trigger.UserMessage.At.UTC().Format(time.RFC3339Nano),
		}
	}
	// 运行期事件回合补证据三段；事件语义与用户留言不同，必须单独挂载后再按
	// 事件顺序重新裁剪（buildSituationBrief 只认用户回合的裁剪顺序）。
	if trigger.Event != nil {
		if err := attachRouterEventBrief(ctx, store, brief, *trigger.Event); err != nil {
			return nil, fmt.Errorf("attach event brief: %w", err)
		}
		// 主动监管：决策时重算水位，而不是复用事件生产时写下的快照 —— 预算
		// （每节点已用重试、最近一小时动作数）必须是最新的，否则同一轮里连发的
		// 两个事件会各自看到「还有余额」。
		// supervision.mode 不再是总闸：事实始终可见，是否执行由动作校验与
		// shadow 干跑决定（见 supervisionActionSplit）。
		{
			switch {
			case routerEventHealthKind(trigger.Event.Kind):
				// 巡检与重启恢复事件没有 Run：现场全在载荷与回复行里，观测按它们重算
				// （turn_stalled 的水位要取实时内存值，不能信事件里的快照）。
				if task, taskErr := store.GetTask(ctx, trigger.Event.TaskID); taskErr == nil {
					brief.Supervision = rs.service.healthEventSupervision(ctx, store, task, *trigger.Event, time.Now().UTC())
				}
			case strings.TrimSpace(trigger.Event.RunID) != "":
				if run, runErr := store.RunflowByID(ctx, trigger.Event.RunID); runErr == nil && run != nil {
					if task, taskErr := store.GetTask(ctx, trigger.Event.TaskID); taskErr == nil {
						brief.Supervision = rs.service.supervisionObservation(ctx, store, task, run, time.Now().UTC())
					}
				}
			}
		}
		if trigger.Event.Kind == RouterEventCompletionBlocked {
			rs.attachCompletionBrief(ctx, store, brief, *trigger.Event)
		}
	}
	// 监管块按事实挂，不按回合来源：任务当前有 Runflow Run 时，用户留言、
	// scheduled_check、worker_request、无 Run 的 turn_settled 都拿到同一份
	// open/failed 水位；没有 Run 才是真的没有可管目标（计划二十四章：权威跟着
	// 任务/Run/节点事实走，不跟着事件来源走）。
	if brief.Supervision == nil {
		if run, runErr := store.RunflowForTask(ctx, task.ID); runErr == nil && run != nil {
			if obs := rs.service.supervisionObservation(ctx, store, task, run, time.Now().UTC()); obs != nil {
				brief.Supervision = obs
			}
		}
	}
	// 三档进度注入：brief 里有 open/failed/unknown 节点且读端口可用时，把
	// 最近正文/工具调用/在途工具挂进 Supervision（见 router_progress_inject.go）。
	// 事件回合同样适用——监管块存在才注入；直连/健康事件块里没有节点数组，
	// attachNodeProgress 直接空转。
	rs.attachNodeProgress(ctx, store, brief)
	rs.attachPendingQuestion(ctx, store, brief)
	rs.attachExecutionObservation(ctx, store, task, brief)
	brief = capSituationBrief(brief)
	return brief, nil
}

// buildSituationBrief 只读任务库与 workflow 目录，不写任何状态。
func buildSituationBrief(
	ctx context.Context,
	store *TaskStore,
	workflows *WorkflowStore,
	config RouterConfig,
	task Task,
	kind RouterTriggerKind,
	userActivityID string,
) (*SituationBrief, error) {
	if store == nil {
		return nil, errors.New("task store unavailable")
	}
	brief := &SituationBrief{
		Version: routerBriefVersion,
		Task: RouterBriefTask{
			ID:                 task.ID,
			RootID:             task.RootID,
			Name:               strings.TrimSpace(task.Name),
			Status:             task.Status,
			CreateWorktree:     task.CreateWorktree,
			WorktreePresent:    strings.TrimSpace(task.WorktreePath) != "",
			MainSessionPresent: strings.TrimSpace(task.MainSessionKey) != "",
		},
		Trigger: RouterBriefTrigger{Kind: kind, Ref: userActivityID},
		Limits: RouterBriefLimits{
			MaxSay:            config.MaxSay,
			MaxActions:        config.MaxActions,
			MaxActionsPerTurn: config.MaxActions,
			DeadlineMS:        int(config.TurnTimeout.Milliseconds()),
		},
		PolicyHints: []string{
			"有活动执行时不要新开 Run 或 direct",
			"不确定时用 router_ask_user，不要猜",
			"不能批准 HumanGate，不能 merge worktree",
			"latest_run.node_summary.unknown 表示进程重启时那一轮结果不明：节点已不在跑，可以用 router_read_node_session 读它的会话说清结果，再决定是否新开一轮",
			"router_read_node_session 默认给最后一段文本，用 offset 往前翻；只能读本任务的会话",
			ReviewCategoriesHint(),
		},
	}
	activities := NewActivityStore(store.db)
	recent, err := activities.List(ctx, task.ID)
	if err == nil {
		brief.RecentActivities = briefActivities(recent, userActivityID)
		if userActivityID != "" {
			if item, err := activities.Get(ctx, userActivityID); err == nil && item != nil {
				brief.Trigger.UserMessage = &RouterBriefUserMessage{
					ID:                item.ID,
					Body:              truncateRouterText(item.Body, routerBriefTriggerBodyLimit),
					WorkflowChoice:    item.WorkflowChoice,
					WorkflowVersionID: item.WorkflowVersionID,
					At:                item.CreatedAt.UTC().Format(time.RFC3339Nano),
				}
			}
		}
	}
	// 新运行时的对话背景：用户留言不落 task_activities，RecentActivities 由
	// router_decisions 持久化留言载荷补齐（与旧行合并按 ID 去重）。旧库任务
	// 没有决策载荷，行为不变。
	if messages, messageErr := listRouterUserMessages(ctx, store.db, task.ID); messageErr == nil && len(messages) > 0 {
		brief.RecentActivities = mergeRecentActivities(brief.RecentActivities, messages)
	}
	if run, err := store.RunflowForTask(ctx, task.ID); err == nil && run != nil {
		// RunflowNode 行是活动执行的另一半证据：投影只在节点终态写，重启把 running
		// 标成 unknown 时投影还是空的（#86）。一次取出，闸门与摘要共用。
		runflowNodes, _ := store.ListRunflowNodes(ctx, run.ID)
		brief.LatestRun = briefRun(ctx, store, run, task, runflowNodes)
		// 闸门按「Run 投影后的状态」判，而不是可能滞后的任务行：任务行写着
		// waiting_user、节点其实还在跑时，Router 会被告知「没有活动执行」，于是
		// 把一条本该转交的留言判成新开一轮。
		//
		// 但「活动」必须还有可变化的节点：整轮 success 的 Run 投影到 waiting_user
		// 只是为了让用户来审核，它已经没有节点会自己再动一下。若仍报成活动执行，
		// 校验层会永久拒绝 run_workflow / message_agent，Router 只能反复劝用户
		// 「先结算 Run」——而界面上根本没有这个入口（#88 现场）。
		// 停住但有 open 节点的 Run 照旧挡新执行。
		status := briefTaskStatus(run, task)
		if isActiveTaskStatus(status) && runflowHasOpenNodes(run, runflowNodes) {
			brief.ActiveExecution = briefActiveExecution(ctx, store, run, task)
		}
		brief.Delivery = briefDelivery(brief)
	}
	brief.Workflows = briefWorkflows(ctx, workflows)
	return capSituationBrief(brief), nil
}

// attachRouterEventUserMessage 用原始留言全文（上限 2000 字节）覆盖 build 阶段
// 写入的 500 字节摘要：事件回合要照着原始要求汇报。
//
// 新运行时的 user_activity_id 是 message_queue 消息 ID，正文真值在
// router_decisions 触发载荷里；查不到才回落旧库的活动行（只服务历史数据）。
func attachRouterEventUserMessage(ctx context.Context, store *TaskStore, brief *SituationBrief, userActivityID string) {
	userActivityID = strings.TrimSpace(userActivityID)
	if userActivityID == "" {
		return
	}
	if record, ok := routerUserMessageByID(ctx, store.db, brief.Task.ID, userActivityID); ok {
		brief.Trigger.UserMessage = &RouterBriefUserMessage{
			ID:                record.ID,
			Body:              truncateRouterText(record.Body, routerEventBriefUserMessageLimit),
			WorkflowChoice:    record.WorkflowChoice,
			WorkflowVersionID: record.WorkflowVersionID,
			At:                record.At.UTC().Format(time.RFC3339Nano),
		}
		return
	}
	// 兼容旧库（只读）：旧事件行的 user_activity_id 指向 task_activities。
	act, err := NewActivityStore(store.db).Get(ctx, userActivityID)
	if err != nil || act == nil {
		return
	}
	brief.Trigger.UserMessage = &RouterBriefUserMessage{
		ID:                act.ID,
		Body:              truncateRouterText(act.Body, routerEventBriefUserMessageLimit),
		WorkflowChoice:    act.WorkflowChoice,
		WorkflowVersionID: act.WorkflowVersionID,
		At:                act.CreatedAt.UTC().Format(time.RFC3339Nano),
	}
}
