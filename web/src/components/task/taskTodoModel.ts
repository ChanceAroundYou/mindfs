import type { KanbanTask } from "../../shared/taskTypes";
import { taskPendingApprovalBadge } from "./pendingApprovalModel";
import { taskRouterAlertBadge } from "./routerAlertModel";
import { taskRouterAskBadge } from "./routerAskModel";

/**
 * 任务卡上的统一待办/提醒入口模型。
 *
 * 服务端把同一条 Router 提问投影成 `pending_approval`（question）与
 * `router_ask` 两份派生字段；worker ask、human_gate、Router 巡检提醒又各有
 * 独立来源。这里把它们归一成一个有序列表，并只按**稳定活动/目标 ID** 去重：
 *
 * - 稳定 ID 不包含标题、正文或任何可被改写的文本，刷新前后不变；
 * - 相同标题的不同活动不会被合并；同一条提问的两种投影只留一个入口；
 * - 顺序由固定优先级决定（worker ask → gate → router question → router alert
 *   → attention），不依赖对象字段枚举顺序。
 *
 * 这里只做投影合并，不接管任何决策：question / human_gate / 受保护动作
 * approval 的交互与提交路径仍在各自的卡片组件里。
 *
 * 问号类入口（worker_ask 与 router_question）在卡片上都画成同一个红色问号；
 * 两者同时命中时并排出现两个问号、语义重复，所以只留排在前面的那个
 * （顺序见下方优先级，worker_ask 排最前）。见 `keepFirstQuestionMark`。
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
  "pending_asks" | "pending_approval" | "router_ask" | "router_alert" | "latest_attention" | "aux_flags"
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

/** 画成问号的入口：会话 worker 透传 ask 与 Router 自己派发的提问。 */
const QUESTION_MARK_KINDS = new Set<TaskTodoKind>(["worker_ask", "router_question"]);

/**
 * 问号类入口最多留一个。
 *
 * worker ask 与 Router ask 都渲染成红色问号，同时命中时卡片上并排两个问号。
 * 按固定优先级保留排在前面的那个（worker ask），后续问号入口丢弃。
 */
export function keepFirstQuestionMark(entries: readonly TaskTodoEntry[]): TaskTodoEntry[] {
  let kept = false;
  const out: TaskTodoEntry[] = [];
  for (const entry of entries) {
    if (QUESTION_MARK_KINDS.has(entry.kind)) {
      if (kept) continue;
      kept = true;
    }
    out.push(entry);
  }
  return out;
}

/** 把任务上的各种待办/提醒投影归一成稳定、去重后的入口列表。 */
export function taskTodoEntries(task: TodoTask | null | undefined): TaskTodoEntry[] {
  if (!task) return [];
  const raw: TaskTodoEntry[] = [];

  if (task.aux_flags?.ask_user_waiting) {
    raw.push({ id: "worker_ask", kind: "worker_ask", attention: true, key: "ask_user" });
  }

  const pending = taskPendingApprovalBadge(task);
  if (pending && pending.kind === "gate") {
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
  const routerAsk = taskRouterAskBadge(task);
  const pendingQuestion = pending && pending.kind === "question" ? pending : null;
  if (routerAsk || pendingQuestion) {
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
  // 问号类入口去重：worker_ask 与 router_question 同时存在时只留第一个。
  // 旧的问号只有来源级身份；持久待办必须按独立 ID 展示和清除。
  const legacy = keepFirstQuestionMark(deduped);
  if (!task.pending_asks?.length) return legacy;
  const pendingEntries: TaskTodoEntry[] = [];
  for (const ask of task.pending_asks) {
    if (!ask.id || ask.source === "node") continue;
    const base = { id: `pending:${ask.id}`, attention: true, since: ask.created_at };
    if (ask.kind === "approval") {
      pendingEntries.push({ ...base, kind: "gate", key: "human_gate", nodeName: ask.action_summary });
    } else if (ask.kind === "question") {
      pendingEntries.push({ ...base, kind: "router_question", key: "router_ask", question: ask.questions?.[0]?.question });
    }
  }
  return dedupeTaskTodoEntries([...pendingEntries, ...legacy]);
}