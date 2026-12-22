import type { KanbanTask } from "../../shared/taskTypes";
import { taskPendingApprovalBadge } from "./pendingApprovalModel";
import { taskRouterAlertBadge } from "./routerAlertModel";
import { taskRouterAskBadge } from "./routerAskModel";

/**
 * 任务卡上的统一待办/提醒入口模型。
 *
 * 服务端把同一条 Router 提问投影成 `pending_approval`（question）与
 * `router_ask` 两份派生字段；human_gate、Router 巡检提醒又各有独立来源。
 * 这里把它们归一成一个有序列表，并只按**稳定活动/目标 ID** 去重：
 *
 * - 稳定 ID 不包含标题、正文或任何可被改写的文本，刷新前后不变；
 * - 相同标题的不同活动不会被合并；同一条提问的两种投影只留一个入口；
 * - 顺序由固定优先级决定（pending_asks → gate → router question → router alert
 *   → attention），不依赖对象字段枚举顺序。
 *
 * 这里只做投影合并，不接管任何决策：question / human_gate / 受保护动作
 * approval 的交互与提交路径仍在各自的卡片组件里。
 *
 * 问号类入口（worker_ask 与 router_question）在卡片上都画成同一个红色问号；
 * 两者同时命中时并排出现两个问号、语义重复，所以只留排在前面的那个。见
 * `keepFirstQuestionMark`。worker ask 的真值源是 `pending_asks`
 * （source=session；G-WTQ 退役的 aux 旗不参与本文件的判定）。
 */
export type TaskTodoKind = "worker_ask" | "gate" | "router_question" | "router_alert" | "attention";

export type TaskTodoEntry = {
  /** 稳定身份：`activity:<id>` 或 `router_ask` / `router_alert:<kind>` 等目标 ID。 */
  id: string;
  kind: TaskTodoKind;
  /** 徽章是否需要脉冲吸引注意；attention 正文块不用徽章。 */
  attention: boolean;
  /** 徽章图标/文案键（与旧 auxBadge 兼容）。 */
  key?: "ask_user" | "human_gate" | "router_ask" | "router_interrupted" | "router_stalled";
  labelKey?: "task.routerAlertInterrupted" | "task.routerAlertStalled";
  activityId?: string;
  nodeName?: string;
  question?: string;
  count?: number;
  since?: string;
  body?: string;
  severity?: string;
  createdAt?: string;
};

type TodoTask = Pick<
  KanbanTask,
  "pending_asks" | "pending_approval" | "router_ask" | "router_alert" | "latest_attention"
>;

/** 按稳定 ID 去重，保留首次出现（顺序即固定优先级）。 */
export function dedupeTaskTodoEntries(entries: readonly TaskTodoEntry[]): TaskTodoEntry[] {
  const seen = new Set<string>();
  const out: TaskTodoEntry[] = [];
  for (const entry of entries) {
    if (seen.has(entry.id)) continue;
    seen.add(entry.id);
    out.push(entry);
  }
  return out;
}

/**
 * worker ask 与 Router ask 投影并存时只留 worker ask。
 *
 * 这是同一语义经两条通路投影出来的重复问号（G-XK）：worker 透传 ask 走
 * pending_asks(source=session) / 旧 aux 旗，Router 提问走 router_ask 投影。
 * 两条都是真实待办，但卡片上并排两个红问号没有信息增量。
 *
 * 只压掉“投影型”router_question（id 不是 pending:*）；来自 pending_asks 的
 * 独立 router question 是不同待办，必须各自保留。
 */
export function keepFirstQuestionMark(entries: readonly TaskTodoEntry[]): TaskTodoEntry[] {
  const hasWorkerAsk = entries.some((entry) => entry.kind === "worker_ask");
  if (!hasWorkerAsk) return [...entries];
  return entries.filter((entry) => entry.kind !== "router_question" || entry.id.startsWith("pending:"));
}

/** 把任务上的各种待办/提醒投影归一成稳定、去重后的入口列表。 */
export function taskTodoEntries(task: TodoTask | null | undefined): TaskTodoEntry[] {
  if (!task) return [];
  const pendingAsks = (task.pending_asks ?? []).filter((ask) => ask.id && ask.source !== "node");
  const hasPendingApproval = pendingAsks.some((ask) => ask.kind === "approval");
  const hasPendingQuestion = pendingAsks.some((ask) => ask.kind === "question");
  const raw: TaskTodoEntry[] = [];

  const pending = taskPendingApprovalBadge(task);
  if (pending && pending.kind === "gate" && !hasPendingApproval) {
    raw.push({
      id: pending.activityId ? `activity:${pending.activityId}` : "gate:pending",
      kind: "gate",
      attention: true,
      key: "human_gate",
      activityId: pending.activityId,
      nodeName: pending.nodeName,
    });
  }

  // pending_approval(question) 与 router_ask 是同一条 Router 提问的两种投影：
  // 有活动 ID 时用它作为稳定身份，没有时退回目标 ID `router_ask`。只产出一个入口。
  // pending_asks 是待办真值；存在同类的 pending ask 时，派生字段不再重复入列。
  const routerAsk = taskRouterAskBadge(task);
  const pendingQuestion = pending && pending.kind === "question" ? pending : null;
  if (!hasPendingQuestion && (routerAsk || pendingQuestion)) {
    const activityId = pendingQuestion?.activityId || "";
    raw.push({
      id: activityId ? `activity:${activityId}` : "router_ask",
      kind: "router_question",
      attention: true,
      key: "router_ask",
      activityId,
      question: routerAsk?.question || pendingQuestion?.title || "",
      count: routerAsk?.count || 1,
      since: routerAsk?.since || "",
    });
  }

  const alert = taskRouterAlertBadge(task);
  if (alert) {
    raw.push({
      id: `router_alert:${alert.key}`,
      kind: "router_alert",
      attention: alert.attention,
      key: alert.key,
      labelKey: alert.labelKey,
      count: alert.count,
      since: alert.since,
    });
  }

  const attention = task.latest_attention;
  const body = typeof attention?.body === "string" ? attention.body.trim() : "";
  if (attention && body) {
    raw.push({
      id: `attention:${typeof attention.created_at === "string" ? attention.created_at : ""}`,
      kind: "attention",
      attention: false,
      body,
      severity: typeof attention.severity === "string" ? attention.severity : "",
      createdAt: typeof attention.created_at === "string" ? attention.created_at : "",
    });
  }

  const deduped = dedupeTaskTodoEntries(raw);
  if (!task.pending_asks?.length) return keepFirstQuestionMark(deduped);
  const pendingEntries: TaskTodoEntry[] = [];
  for (const ask of task.pending_asks) {
    if (!ask.id || ask.source === "node") continue;
    const base = { id: `pending:${ask.id}`, attention: true, since: ask.created_at };
    if (ask.kind === "approval") {
      pendingEntries.push({ ...base, kind: "gate", key: "human_gate", nodeName: ask.action_summary });
    } else if (ask.kind === "question") {
      // worker 透传的 ask（source=session）画 worker 问号；Router 派发的
      // （router/workflow_gate/action_gate）走 router_ask 徽标。
      const kind: TaskTodoKind = ask.source === "session" ? "worker_ask" : "router_question";
      const key = ask.source === "session" ? "ask_user" : "router_ask";
      pendingEntries.push({ ...base, kind, key, question: ask.questions?.[0]?.question });
    }
  }
  // 问号类入口去重放在合并之后：worker ask（pending_asks 投影）与 router_ask
  // 投影是同屏可能并排的两个问号，只留排在前面的那个。
  // 持久待办按独立 ID 展示和清除。
  return keepFirstQuestionMark(dedupeTaskTodoEntries([...pendingEntries, ...deduped]));
}