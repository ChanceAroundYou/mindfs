/**
 * 任务/看板助手的纯函数。
 * 拆自 appSupport.tsx（2026-09 App.tsx 拆分）。
 */

// 类型依赖使用 import type，避免在运行时引入 i18n 与 task service 模块。
import type { MessageKey, MessageParams } from "../i18n";
import type { KanbanTask, TaskDetail } from "../services/tasks";
import type { WorkflowChoice } from "../shared/taskComments";
import { scopeKey } from "../shared/scope";
import { formatCompactTime } from "../shared/datetime";

/**
 * 任务内联编辑器取 @文件 / /命令 候选时用的 agent，也是新建任务面板 selector
 * 未显式选择时展示的默认值。选中的 agent 随首条留言一起落库；任务的第一轮仍由
 * router 决定走哪条执行路径。
 */
export const DEFAULT_TASK_AGENT = "claude";

const TASK_TITLE_MAX_CHARS = 30;
const TASK_TITLE_MIN_CHARS = 12;
const TASK_TITLE_TRIVIAL = /^(?:你好|您好|hi|hello|hey|请|麻烦|帮忙|帮我|please|thanks|thank you|help)[\s,，。.!！?？、]*$/iu;
const TASK_TITLE_TOKEN = /\[(?:file|read file|use skill):[^\]]*\]/giu;

function normalizeTaskTitleLine(raw: string): string {
  return raw
    .replace(TASK_TITLE_TOKEN, " ")
    .replace(/^\s*#{1,6}\s+/, "")
    .replace(/^\s*>\s*/, "")
    .replace(/^\s*[-*+]\s+\[[ xX]\]\s+/, "")
    .replace(/^\s*[-*+]\s+/, "")
    .replace(/^\s*\d+[.)、]\s+/, "")
    .replace(/\*\*|__|`/g, "")
    .replace(/\s+/g, " ")
    .trim();
}

function compactTaskTitle(line: string): string {
  let title = "";
  for (const clause of line.split(/[。！？!?；;，,]/u).map((part) => part.trim()).filter(Boolean)) {
    title = title ? `${title}，${clause}` : clause;
    if (Array.from(title).length >= TASK_TITLE_MIN_CHARS) break;
  }
  const chars = Array.from(title);
  if (chars.length <= TASK_TITLE_MAX_CHARS) return title;
  let cut = chars.slice(0, TASK_TITLE_MAX_CHARS).join("");
  const lastSpace = cut.lastIndexOf(" ");
  if (lastSpace >= Math.floor(TASK_TITLE_MAX_CHARS * 0.4)) cut = cut.slice(0, lastSpace);
  return `${cut.trimEnd()}…`;
}

/**
 * 从首条留言取一个短标题：跳过围栏代码、文件/skill token 与纯问候，
 * 取第一个有正文的行，按标点聚合成不少于 12 字的标题，最长 30 字。
 */
export function taskTitleFromPrompt(prompt: string): string {
  let inFence = false;
  for (const raw of String(prompt || "").split(/\r?\n/)) {
    if (/^\s*```/.test(raw)) {
      inFence = !inFence;
      continue;
    }
    if (inFence) continue;
    const line = normalizeTaskTitleLine(raw);
    if (!line || TASK_TITLE_TRIVIAL.test(line) || !/[\p{L}\p{N}]/u.test(line)) continue;
    return compactTaskTitle(line);
  }
  return "";
}

/**
 * 默认任务名：优先用首条留言生成的短标题；留言没有可用文本时退回
 * `任务 12-09 14:30`（跨年时 `任务 2025-12-09`）。
 */
export function defaultTaskName(fallbackTitle: string, prompt = "", now: Date = new Date()): string {
  const fromPrompt = taskTitleFromPrompt(prompt);
  if (fromPrompt) return fromPrompt;
  return [fallbackTitle.trim(), formatCompactTime(now.toISOString())].filter(Boolean).join(" ");
}

export function taskProjectScopeKey(rootId: string, nodeId?: string | null): string {
  return scopeKey(nodeId || "", rootId);
}

export function parseTaskProjectScopeKey(value: string): { rootId: string; nodeId: string } {
  const key = String(value || "").trim();
  const separator = key.lastIndexOf("::");
  if (separator < 0) return { rootId: key, nodeId: "" };
  return { rootId: key.slice(separator + 2), nodeId: key.slice(0, separator) };
}

/** Explicit node scope never falls back to a same-named project's metadata on another node. */
export function findTaskProjectRoot(
  rootId: string,
  nodeId: string | null | undefined,
  byKey: Record<string, any>,
  byId: Record<string, any>,
): any | undefined {
  const id = String(rootId || "").trim();
  if (!id) return undefined;
  const node = String(nodeId || "").trim();
  return node ? byKey[taskProjectScopeKey(id, node)] : byId[id];
}

export function isTerminalKanbanTask(task: KanbanTask): boolean {
  return task.status === "success" || task.status === "fail" || task.status === "cancelled";
}

export function parseTaskSessionErrorMessage(error?: string): string {
  const raw = String(error || "").trim();
  if (!raw) return "";
  try {
    const parsed = JSON.parse(raw) as { message?: unknown };
    return typeof parsed.message === "string" && parsed.message.trim() ? parsed.message.trim() : raw;
  } catch {
    return raw;
  }
}

export function parseTaskSessionErrorDetails(error?: string): string[] {
  const raw = String(error || "").trim();
  if (!raw) return [];
  try {
    const parsed = JSON.parse(raw) as { data?: unknown };
    if (Array.isArray(parsed.data)) return parsed.data.map((item) => String(item)).filter(Boolean);
    if (parsed.data === undefined || parsed.data === null) return [];
    return [String(parsed.data)];
  } catch {
    return [];
  }
}

export function taskStatusLabel(status: string, t: (key: MessageKey, params?: MessageParams) => string): string {
  const labels: Record<string, MessageKey> = {
    pending: "task.status.pending",
    running: "task.status.running",
    waiting_user: "task.status.waitingUser",
    paused: "task.status.paused",
    success: "task.status.success",
    fail: "task.status.fail",
    cancelled: "task.status.cancelled",
    approved: "task.status.approved",
    rejected: "task.status.rejected",
  };
  return labels[status] ? t(labels[status]) : status || "-";
}

/**
 * 任务状态色。看板卡、工作台卡、任务详情面板共用这一份 —— 三处各写一套的话，
 * 「已完成到底该是绿还是灰」迟早会分叉。
 *
 * 色值走 index.css 的 --status-* token，深浅主题各自给值（meadow/moss 是浅色，继承 :root）。
 * 注意别和 stream/ToolCallCard.tsx 里那份 statusColors 混：那份是工具调用的生命周期
 * （in_progress / complete / error），词表不同，混用会让两边互相污染。
 */
export function taskStatusColor(status: string): string {
  const colors: Record<string, string> = {
    pending: "var(--text-secondary)",
    running: "var(--accent-color)",
    waiting_user: "var(--status-warn)",
    paused: "var(--text-secondary)",
    success: "var(--status-ok)",
    approved: "var(--status-ok)",
    fail: "var(--status-bad)",
    rejected: "var(--status-bad)",
    cancelled: "var(--text-secondary)",
  };
  return colors[status] || "var(--text-secondary)";
}

/**
 * 任务的第一条用户留言（卡片正文、内联编辑器回填都用它）。
 *
 * 阶段模型删除后，这条信息只落在建任务时写入的 `task_created` 事件里
 * （payload 是 `{"input": "..."}`）。事件按创建顺序返回，取第一条即可。
 */
export function firstTaskInputFromDetail(detail: TaskDetail): string {
  const events = detail.events || [];
  const created = events.find((event) => event.type === "task_created");
  if (!created?.payload_json) return "";
  try {
    const payload = JSON.parse(created.payload_json) as { input?: unknown };
    return typeof payload.input === "string" ? payload.input : "";
  } catch {
    return "";
  }
}

/**
 * 卡片上要显示的会话入口。对话式任务只有一条主线会话（workflow 节点会话不进
 * 卡片操作行），所以这里就是 main_session_key。
 */
export function taskSessionKeysFromDetail(detail: TaskDetail): string[] {
  const mainKey = String(detail.task.main_session_key || "").trim();
  return mainKey ? [mainKey] : [];
}

export function normalizeFastService(
  value: unknown,
): "" | "on" | "off" {
  return value === "on" || value === "off" ? value : "";
}

export type TaskInlineAttachment = {
  id: string;
  file: File;
  previewUrl?: string;
  isImage: boolean;
};

export type TaskInlineEditState = {
  text: string;
  /**
   * 面板的目标项目。从工作台发起时是那个面板里选的项目，不一定是当前项目；
   * 缺省表示当前项目（看板入口永远落在当前项目上）。
   */
  targetRootId?: string;
  /** 项目 ID 在多个节点可能重名；面板的查询、存储与创建都必须保留目标节点。 */
  targetNodeId?: string;
  /**
   * 面板上是否显示「项目」下拉。只有工作台入口会置 true（它不知道当前在哪个项目）；
   * 看板入口为 false —— 那里项目已经定了，多一个选不了的项目下拉只是噪声。
   * 换项目时要重算 worktree 偏好和 canToggleWorktree，按 nodeId::rootId 分项目保存。
   */
  allowProjectSwitch?: boolean;
  createWorktreePerRoot?: Record<string, { createWorktree: boolean; worktreeBranchMode: "new" | "existing"; worktreeBranch: string }>;
  /** 新建时的任务名 */
  name?: string;
  /** 首条留言显式选择的 agent；空表示交给主会话默认。 */
  agent?: string;
  /**
   * 建完是否立刻开跑。默认 true：首条留言马上交给 Router（和改造前一致）。
   * 勾掉时任务只落卡、留言以 queued 进对话流，等用户在对话里点「立即执行」。
   */
  startImmediately: boolean;
  /**
   * 首条留言的工作流选择。与任务详情输入框同一套取值：`empty` 交给 Router 自动挑，
   * `specified` 用 `workflowVersionId` 指定的版本，`disabled` 直接对话不跑工作流。
   */
  workflowChoice: WorkflowChoice;
  workflowVersionId: string;
  createWorktree: boolean;
  worktreeBranchMode: "new" | "existing";
  worktreeBranch: string;
  canToggleWorktree: boolean;
  attachments: TaskInlineAttachment[];
};