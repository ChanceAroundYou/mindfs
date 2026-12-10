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

// 默认标题是「浓缩摘要」，不是截取开头：中文按字、连续英文/数字按 1 个字计，
// 保证 worktree/workflow 这类术语不会一个词吃掉整条预算。
const TASK_TITLE_MAX_UNITS = 10;
const TASK_TITLE_MIN_UNITS = 3;
const TASK_TITLE_TRIVIAL = /^(?:你好|您好|hi|hello|hey|请|麻烦|帮忙|帮我|please|thanks|thank you|help)[\s,，。.!！?？、]*$/iu;
const TASK_TITLE_TOKEN = /\[(?:file|read file|use skill):[^\]]*\]/giu;
const TASK_TITLE_CLAUSE_SPLIT = /[，,。；;！!？?]|\s*(?:然后|接着|之后|另外|同时|并且|而且|最后|改完后|完成后|做完后)\s*/u;
const TASK_TITLE_REQUEST_LEAD =
  /^(?:(?:请|麻烦|劳驾|拜托)(?:你|您)?(?:帮我|帮忙)?|帮我|帮忙|能否|可否|能不能|可不可以|是否可以|是否能|可以(?:帮我|帮忙)?|你能|你可以|我想|我要|我需要|需要你|想要|希望你)[\s:：]*/u;
const TASK_TITLE_OBJECT_MARKER = /^(?:把|将|给|让|对)\s*/u;
const TASK_TITLE_SCAFFOLD_LEAD =
  /^(?:加上|加|处理|检查|看一下|看看|落地|应用|搞|弄|做个|做|写个|写)\s*/u;
const TASK_TITLE_ACTION_LEAD =
  /^(?:实现|支持|修复|修正|调整|优化|改造|重构|新增|添加|改成|改为|换成|换为|去掉|删除|移除|接入|补上|补齐|完善|整理|拆分|合并|统一|更新|修改|编辑|打开|关闭|显示|隐藏)\s*/u;
const TASK_TITLE_ACTION_INFIX = /(?:改成|改为|换成|换为|调整为|变为|变成|挪到|移到|挪至|移至|放到|放在|挂到|放置到)/u;
const TASK_TITLE_PREPOSITION_LEAD = /^(?:按|用|从|以|通过|基于|针对)\s*/u;
const TASK_TITLE_PARTICLES = /(?:的|地|得|了|着|一下|一个|这个|那个|这些|那些)/gu;
const TASK_TITLE_GENERIC =
  /^(?:改完|做完|完成|最后|然后|之后|另外|同时|并且|而且|落地|前端|后端|验证|测试|检查|执行|处理|继续|记得|注意|一下|再|也|就|都|先|后|完)+$/u;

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

function condenseTaskTitle(line: string): string {
  const clauses = line
    .split(TASK_TITLE_CLAUSE_SPLIT)
    .map((part) => stripTaskTitleNoise(part))
    .filter((part) => part.length > 0 && !TASK_TITLE_GENERIC.test(part));
  const source = clauses.length > 0 ? clauses : [stripTaskTitleNoise(line)].filter(Boolean);
  if (source.length === 0) return "";

  let title = fitTaskTitle(source[0]);
  // 第一个分句不足以自成标题时，向后拼接；仍然不越过 10 个字的预算。
  for (let i = 1; i < source.length && taskTitleUnits(title) < TASK_TITLE_MIN_UNITS; i++) {
    const joined = `${title}，${source[i]}`;
    if (taskTitleUnits(joined) > TASK_TITLE_MAX_UNITS) break;
    title = joined;
  }
  return title;
}

// 去掉请求口吻与不承载信息的虚词；这些词删掉不改变语义，只占预算。
function stripTaskTitleNoise(clause: string): string {
  let out = clause.trim().replace(TASK_TITLE_REQUEST_LEAD, "");
  out = out.replace(TASK_TITLE_OBJECT_MARKER, "").replace(TASK_TITLE_SCAFFOLD_LEAD, "");
  out = out
    .replace(/([A-Za-z0-9])级/gu, "$1")
    .replace(TASK_TITLE_PARTICLES, "")
    .replace(/\s+/g, " ")
    .trim();
  return out;
}

// 超预算时优先保留「改成了什么」：取动作动词之后的部分（例如「改成按工作流
// 折叠展示」→「工作流折叠展示」），这比继续截前半句更接近概括。
function fitTaskTitle(clause: string): string {
  if (taskTitleUnits(clause) <= TASK_TITLE_MAX_UNITS) return clause;

  const action = TASK_TITLE_ACTION_INFIX.exec(clause);
  if (action) {
    const head = stripTaskTitleNoise(clause.slice(0, action.index)).replace(TASK_TITLE_ACTION_LEAD, "");
    const tail = stripTaskTitleNoise(clause.slice(action.index + action[0].length))
      .replace(TASK_TITLE_PREPOSITION_LEAD, "")
      .trim();
    const tailUnits = taskTitleUnits(tail);
    if (tailUnits >= 2 && tailUnits <= TASK_TITLE_MAX_UNITS) {
      const headUnits = taskTitleUnits(head);
      if (headUnits >= 2 && headUnits + tailUnits <= TASK_TITLE_MAX_UNITS) return `${head}${tail}`;
      return tail;
    }
  }

  const stripped = stripTaskTitleNoise(clause.replace(TASK_TITLE_ACTION_LEAD, ""));
  if (taskTitleUnits(stripped) >= 2 && taskTitleUnits(stripped) <= TASK_TITLE_MAX_UNITS) {
    return stripped;
  }

  return trimTaskTitleToUnits(stripped || clause, TASK_TITLE_MAX_UNITS);
}

// 中文按字计；连续的英文/数字（如 worktree、d8b70f6c）按 1 个字计。
export function taskTitleUnits(text: string): number {
  return taskTitleTokens(text).length;
}

function trimTaskTitleToUnits(text: string, max: number): string {
  const tokens = taskTitleTokens(text);
  if (tokens.length <= max) return text;
  // 尽量从语义边界之后开始截，避免把「登录页的问题」切成「跳回登」。
  const boundaries = [...text.matchAll(/[的候后时]/gu)];
  for (let i = boundaries.length - 1; i >= 0; i--) {
    const tail = text.slice(boundaries[i].index + 1).trim();
    const units = taskTitleUnits(tail);
    if (units >= 3 && units <= max) return tail;
  }
  return tokens.slice(0, max).join("").trim();
}

function taskTitleTokens(text: string): string[] {
  return text.match(/[A-Za-z0-9][A-Za-z0-9_.+#-]*|[㐀-鿿豈-﫿]|[^\s]/gu) ?? [];
}

/**
 * 从首条留言取一个短标题：跳过围栏代码、文件/skill token 与纯问候，
 * 取第一个有正文的分句，按语义精简到 10 个显示单位以内（中文按字，
 * 连续英文/数字按 1 个字计），不加省略号。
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
    return condenseTaskTitle(line);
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