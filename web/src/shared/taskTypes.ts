// 状态词表里没有 queued：该状态已退役（task_store 的 migrate() 无条件把 queued 归入 pending，
// 见 G-Y 看板重做）。留着它只会让「排队/调度位」这套已删模型在前端有复活路径。
// 最终 Task 状态只有四个：pending / running / success / cancelled。
// 旧 waiting_user、paused 合并回 pending，旧 fail 一次性迁为 cancelled。
// 看板用 started_at 把 pending 再分成「未开始」与「待处理」两个展示列。
export type TaskStatus = "pending" | "running" | "success" | "cancelled";

export type PendingAskSource = "node" | "router" | "workflow_gate" | "action_gate" | "session";

export type PendingAskPayload = {
  id: string;
  task_id?: string;
  runflow_id?: string;
  node_id?: string;
  /** 统一待办表归属的根；全局待办回答接口要求带回 root_id。 */
  root_id?: string;
  source: PendingAskSource;
  kind?: string;
  session_key?: string;
  tool_call_id?: string;
  questions?: Array<{
    id?: string;
    question?: string;
    header?: string;
    options?: Array<{ label?: string; description?: string }>;
  }>;
  action_summary?: string;
  action_kind?: string;
  action_reason?: string;
  action_target?: Record<string, unknown>;
  action_payload?: Record<string, unknown>;
  action_precondition?: Record<string, unknown>;
  created_at?: string;
  updated_at?: string;
};

export type KanbanTask = {
  project_managed?: boolean;
  project_id?: string;
  id: string;
  task_number?: number;
  root_id: string;
  name?: string;
  task_template_id: string;
  task_template_name: string;
  create_worktree?: boolean;
  worktree_branch_mode?: "new" | "existing";
  worktree_branch?: string;
  status: TaskStatus;
  /** pending 是否已经启动：空 = 未开始，非空 = 待处理（即使暂时没有执行中的节点/请求）。 */
  started_at?: string;
  /** 待处理原因（后端派生或落库），仅用于卡片/详情解释当前状态。 */
  pending_reason?: string;
  /** 最近一次失败原因；任务状态仍是 cancelled 时也能看见真实错误。 */
  last_error?: string;
  /** 当前 Router 会话（后端新契约，旧数据可能为空）。 */
  router_session_key?: string;
  /** 当前/Router 关联的 Runflow id（后端新契约，旧数据可能为空）。 */
  runflow_id?: string;
  /**
   * 统一待办列表（后端新契约）：Node/Router/WorkflowGate/ActionGate/Session 的未解决问题。
   * 旧数据可能没有该字段，因此只做可选消费，不伪造。
   */
  pending_asks?: PendingAskPayload[];
  execution_engine?: "legacy" | "workflow" | "conversation" | string;
  workflow_retryable?: boolean;
  main_session_key?: string;
  /**
   * 最近一轮结算后的可读结果（成功摘要是节点汇报，失败/等待是原因）。
   * 卡片用它回答「这个任务最后做到了什么」；空 = 还没有一轮结算过。
   */
  result_summary?: string;
  worktree_root_id?: string;
  worktree_path?: string;
  /** 派生（服务端算，不落库）：worktree_path 指向的目录已经不在了。 */
  worktree_missing?: boolean;
  /**
   * 这个任务**曾经建出过一个 worktree**（服务端落库，清归属时不清它）。
   *
   * 为什么必须要：worktree_path 为空有两种相反的含义 ——
   * 「还没建」和「建过、记录被清掉了」。只有这一个字段能把两者分开。
   * 没有它，「路径为空」会被一律显示成「已收尾」—— 2026-10-01 实测
   * 就是这样：一个仍在使用的 worktree 被标成了活已经并回主干。
   */
  worktree_built?: boolean;
  labels?: string[];
  created_at: string;
  updated_at: string;
  completed_at?: string;
  /**
   * 非空 = 已归档（服务端落库）。归档只是任务自己的标记：卡片从工作台隐藏、
   * 留在看板「已结束 → 归档」子组；相关会话同样只被打上归档标记，没有被删除。
   */
  archived_at?: string;
  /**
   * 前端**传输级**标记：这条任务是从哪台机器取回来的（后端不返）。
   *
   * 同名项目在多台机器上各有一份是常态（fn 与 pc 都有 `docs`），而按 rootId
   * 反查节点的那张表每个 id 只留得下一条。卡片动作（完成/删除/暂停/重开）必须
   * 认这个标记，否则会把 A 机器的卡派给 B 机器，服务端回 `sql: no rows`。
   * 见 services/task/routing.ts 与 useWorkspaceBoard 的扇出打标。
   */
  _nodeId?: string;
  /**
   * Router 还没处理完的巡检/恢复事件（后端派生字段，不落库）。
   * `kind` 只会是 `turn_interrupted` / `turn_stalled`；处理后服务端不再下发。
   */
  router_alert?: {
    kind: string;
    count?: number;
    since?: string;
  };
  /**
   * Router 自己派发的提问（后端派生字段，不落库）。与会话 worker 透传的 ask
   * 分源：这里只认 `session_key` 为空的 `waiting_user` 提问卡。worker 透传的
   * ask 走统一待办 `pending_asks`（source=session，G-WTQ 前的 aux_flags 已退役）。
   */
  router_ask?: {
    count?: number;
    since?: string;
    question?: string;
  };
  /**
   * 最新一条可见提醒（后端派生字段，不落库）。severity 为 info / warning / error，
   * 存量行可能为空（按 info 着色）。
   */
  latest_attention?: {
    body?: string;
    severity?: string;
    created_at?: string;
  };
  /**
   * 等你在任务里动手的审批/提问（后端派生字段，不落库）。`kind` 为 `gate`
   * （工作流 human_gate 审批）或 `question`（Router 提问）。`router_ask` 只认
   * `question`，这张卡是它和 gate 的合一口径；会话 worker 透传的 ask 仍走
   * `pending_asks`（source=session）。
   */
  pending_approval?: {
    kind?: string;
    activity_id?: string;
    title?: string;
    node_name?: string;
    created_at?: string;
  };
};

export type TaskEvent = {
  id: string;
  task_id: string;
  type: string;
  payload_json?: string;
  created_at: string;
};

export type TaskDetail = {
  task: KanbanTask;
  events: TaskEvent[];
};

export type TaskOverviewItem = {
  root_id: string;
  root_name: string;
  task: KanbanTask;
  /**
   * 前端跨节点扇出时打的标，**后端不返**（后端 Overview 遍历本节点 roots，不知道自己在哪个节点上）。
   * 可选是为了让直接用 /api/tasks/overview 的调用方类型照旧成立。
   */
  nodeId?: string;
};

export type ProjectPlanEntry = { title: string; status?: string };
export type ProjectPlan = { goal?: string; stage?: string; goals?: ProjectPlanEntry[]; stages?: ProjectPlanEntry[]; roadmap: string };
