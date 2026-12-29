import type { TimelineItem } from "../../hooks/useSessionStream";
import type { AgentStatus } from "../../services/agents";
import type { TokenUsage, ToolCall } from "../../services/session";
import type { Locale } from "../../i18n/index";
import type { UploadAttachment } from "./sessionViewerTypes";

export const uploadTokenPattern = /\[(?:read file|file):\s*([^\]]+)\]/g;

export function basename(path: string): string {
  const normalized = (path || "").replace(/\\/g, "/");
  const parts = normalized.split("/");
  return parts[parts.length - 1] || path;
}

export function isImagePath(path: string): boolean {
  return /\.(png|jpe?g|gif|webp|bmp|svg)$/i.test(path);
}

export function extractUploadAttachments(content: string): UploadAttachment[] {
  const attachments: UploadAttachment[] = [];
  uploadTokenPattern.lastIndex = 0;
  let match: RegExpExecArray | null;
  while ((match = uploadTokenPattern.exec(content || "")) !== null) {
    const path = match[1].trim();
    attachments.push({
      path,
      name: basename(path),
      isImage: isImagePath(path),
    });
  }
  return attachments;
}

export function stripImageAttachmentTokens(content: string): string {
  if (!content) {
    return "";
  }
  const stripped = content.replace(
    uploadTokenPattern,
    (fullMatch, rawPath: string) => {
      const path = String(rawPath || "").trim();
      if (!isImagePath(path)) {
        return fullMatch;
      }
      return "";
    },
  );
  return stripped.replace(/\n{3,}/g, "\n\n").replace(/^[\n\s]+|[\n\s]+$/g, "");
}

export function stripUploadAttachmentTokens(content: string): string {
  if (!content) {
    return "";
  }
  return content
    .replace(uploadTokenPattern, "")
    .replace(/\n{3,}/g, "\n\n")
    .replace(/^[\n\s]+|[\n\s]+$/g, "");
}

export function formatContextWindowPercent(contextWindow?: {
  totalTokens: number;
  modelContextWindow: number;
}) {
  const usedTokens = Math.max(0, Number(contextWindow?.totalTokens || 0));
  const modelContextWindow = Math.max(
    0,
    Number(contextWindow?.modelContextWindow || 0),
  );
  if (!usedTokens || !modelContextWindow) {
    return null;
  }
  const usedRatio = Math.max(0, Math.min(1, usedTokens / modelContextWindow));
  return {
    usedTokens,
    usedRatio,
    percent: Math.round(usedRatio * 100),
  };
}

export function formatCompactTokenCount(value: number) {
  if (!Number.isFinite(value) || value <= 0) {
    return "0";
  }
  if (value >= 1_000_000) {
    return `${Math.round(value / 1_000_000)}M`;
  }
  if (value >= 1_000) {
    return `${Math.round(value / 1_000)}K`;
  }
  return String(Math.round(value));
}

export function modelDisplayName(
  agents: AgentStatus[] | undefined,
  agentName?: string,
  modelID?: string,
): string {
  const model = `${modelID || ""}`.trim();
  if (!model) {
    return "";
  }
  const agent = (agents || []).find(
    (item) => item.name === `${agentName || ""}`.trim(),
  );
  const match = (agent?.models || []).find((item) => item.id === model);
  return `${match?.name || ""}`.trim() || model;
}

/** 模型信息的最小形状：轮次页脚与会话常驻状态条共用。 */
export type ModelMetaLike = {
  agent?: string;
  model?: string;
  modelDisplayName?: string;
  effort?: string;
  fastService?: string;
};

export function formatModelMeta(
  meta: ModelMetaLike | undefined,
  agents?: AgentStatus[],
): string {
  if (!meta) {
    return "";
  }
  const parts = [
    `${meta.modelDisplayName || ""}`.trim() ||
      modelDisplayName(agents, meta.agent, meta.model),
    meta.effort,
  ]
    .map((value) => `${value || ""}`.trim())
    .filter(Boolean);
  if (`${meta.fastService || ""}`.trim().toLowerCase() === "on") {
    parts.push("fast");
  }
  return parts.join("·");
}

export const formatTime = (isoString: string | undefined, locale: Locale) => {
  if (!isoString) return "";
  try {
    const date = new Date(isoString);
    const now = new Date();
    const isToday = date.toDateString() === now.toDateString();
    const isThisYear = date.getFullYear() === now.getFullYear();
    const timeStr = date.toLocaleTimeString(locale, {
      hour: "2-digit",
      minute: "2-digit",
      hour12: false,
    });
    if (isToday) return timeStr;
    const month = (date.getMonth() + 1).toString().padStart(2, "0");
    const day = date.getDate().toString().padStart(2, "0");
    if (isThisYear) return `${month}-${day} ${timeStr}`;
    return `${date.getFullYear()}-${month}-${day} ${timeStr}`;
  } catch {
    return "";
  }
};

export function resolveSessionTailDisplay(
  sessionUpdatedAt: string | undefined,
  turnTimestamp: string | undefined,
): { timestamp: string | undefined; hasNewerSessionActivity: boolean } {
  const sessionTime = Date.parse(sessionUpdatedAt || "");
  const turnTime = Date.parse(turnTimestamp || "");
  const hasNewerSessionActivity =
    Number.isFinite(sessionTime) && (!Number.isFinite(turnTime) || sessionTime > turnTime);
  return {
    timestamp: hasNewerSessionActivity ? sessionUpdatedAt : turnTimestamp,
    hasNewerSessionActivity,
  };
}

export const formatToolCallFallbackResult = (toolCall: Partial<ToolCall>): string => {
  const kind = (toolCall.kind || "").toLowerCase();
  if (kind === "read") return "";
  const rawInput = toolCall.meta?.input;
  if (typeof rawInput === "string" && rawInput.trim() !== "") {
    const todoMarkdown = formatTodoToolCallInput(rawInput);
    if (todoMarkdown) return todoMarkdown;
    return rawInput;
  }
  const rawOutput = toolCall.meta?.output;
  if (typeof rawOutput === "string" && rawOutput.trim() !== "")
    return rawOutput;
  return "";
};

export const formatTodoToolCallInput = (rawInput: string): string => {
  try {
    const parsed = JSON.parse(rawInput) as {
      todos?: Array<{
        content?: string;
        status?: string;
        activeForm?: string;
      }>;
    };
    if (!Array.isArray(parsed?.todos) || parsed.todos.length === 0) {
      return "";
    }
    const lines = parsed.todos
      .map((todo) => {
        const content = `${todo?.content || ""}`.trim();
        const activeForm = `${todo?.activeForm || ""}`.trim();
        const status = `${todo?.status || ""}`.trim().toLowerCase();
        if (status === "completed") {
          const label = content || activeForm;
          return label ? `- [x] ${label}` : "";
        }
        if (status === "in_progress") {
          const label = activeForm || content;
          return label ? `- [ ] ${label} _(in progress)_` : "";
        }
        const label = content || activeForm;
        return label ? `- [ ] ${label}` : "";
      })
      .filter(Boolean);
    return lines.join("\n");
  } catch {
    return "";
  }
};

export function isAuxiliaryTimelineItem(item: TimelineItem | null): boolean {
  return (
    item?.type === "tool" ||
    item?.type === "thought" ||
    item?.type === "todo" ||
    item?.type === "plan" ||
    item?.type === "compact"
  );
}

/**
 * 每个已完成轮次在时间线里的**唯一**收尾下标。
 *
 * - 与 `isStreaming` 无关 —— pending 轮询翻转不会让轮次边界闪；
 * - 与相邻项类型无关 —— 工具卡分组、瞬时行都不会算错边界；
 * - 按轮次身份去重 —— 同一轮后面的瞬时时/持久行不会各算一次。
 *
 * 底部尾行的接管下标与间距由 `selectSessionTail` 一次算出，不直接取最新一项。
 */
export function collectCompletedTurnEndIndices(
  items: readonly TimelineItem[],
): Map<string, number> {
  const last = new Map<string, number>();
  items.forEach((item, index) => {
    const meta = item.turnMeta;
    if (meta?.completed) last.set(meta.turnKey, index);
  });
  return last;
}

/**
 * 最新一个**已完整结束**轮次的收尾下标；没有则 -1。
 *
 * 底部控件槽只显示一个轮次：运行中让位给等待提示，空闲时显示最新完成轮。
 * 仍以 `turnMeta.completed` 为唯一判据 —— 客户端流式/轮询状态不参与，收尾后不会闪。
 */
export function findLatestCompletedTurnIndex(
  items: readonly TimelineItem[],
): number {
  for (let i = items.length - 1; i >= 0; i -= 1) {
    if (items[i]?.turnMeta?.completed) return i;
  }
  return -1;
}

/**
 * 底部尾行的唯一选择器：左槽接管哪一轮的控件，以及尾行离上一行的间距。
 *
 * 尾行永远追加在**时间线最后一项之后**，所以间距必须由最后一项决定，不能由「最新完成轮」
 * 决定：用户刚发出消息就停止时，最后一项是 user_text，最新完成轮却是上一条 assistant；
 * 若沿用 assistant 的 -10px，尾行会被拽进用户消息的控件行（2026-11-29 真机截图）。
 *
 * 同理，只有最新完成轮**本身就是最后一项**时才把它的控件提到尾行；一旦后面又出现了
 * 用户消息/运行中的轮次，它已经是历史轮，控件应留在自己的收尾位置，不能搬到尾行下面。
 * 等待提示只占用尾行。已完成回复仍保留各自的操作，未完成回复没有可 Fork 的序号。
 */
export function selectSessionTail(
  items: readonly TimelineItem[],
  waiting = false,
  suppressTailActions = false,
): {
  actionsIndex: number;
  skipActionsIndex: number;
  marginTop: string;
} {
  const last = items[items.length - 1] ?? null;
  const latest = findLatestCompletedTurnIndex(items);
  // 尾行只能接管「就在最后一项收尾」的轮次；后面还有内容时保持历史轮原位。
  const actionsIndex =
    !waiting && latest >= 0 && latest === items.length - 1 ? latest : -1;
  // 只有尾行实际渲染这组按钮时，时间线才需要让位。
  const followsActions = waiting && latest >= 0 && latest === items.length - 1;
  return {
    actionsIndex,
    skipActionsIndex: suppressTailActions && followsActions ? latest : actionsIndex,
    // 上一行已是操作按钮，不能再用正文的负边距把等待提示叠上去。
    marginTop: last && !followsActions ? turnFooterMarginTop(last) : "0",
  };
}

/**
 * 非尾行控件行离上一行的上外边距。
 *
 * 正文是 markdown，段落自带约 10px 下边距，-10px 正好收紧、页脚紧贴段落底部；
 * 思考（ThinkingBlock）、工具卡、组卡、待办、计划、压缩块都是**自带边框与内边距的
 * 卡片**，没有段落下边距可抵，负外边距会把页脚拽进卡片里（2026-11-16 真机：
 * `/compact` 那一轮页脚的图标与 `78%-used` 被压缩块下沿吞掉）。
 *
 * 最新一轮的控件行在底部尾行里，由尾行统一控制间距，不经过这里。
 */
const CONTROL_ROW_GAP = "10px";

export function turnFooterMarginTop(item: TimelineItem | null): string {
  // 控件行到上一块内容的**视觉**间距统一为 10px。
  // - 正文：markdown 段落自带 `1em`(15px) 下边距 + 约 5px 行框余量，给人眼约 10px；
  //   因此仍用 -10px 把页脚拉回字形底部，抵消的正是这两个值。
  // - 用户气泡 / 思考块 / 工具卡 / 待办 / 计划 / 压缩块：自带边框与内边距，没有可抵消的
  //   段落下边距，直接给 +10px。历史上这里写 4px，导致卡片收尾时上方只有 4px、正文收尾
  //   却有约 10px，视觉上「上紧下松」（2026-11-29 真机两张截图对比）。
  switch (item?.type) {
    case "user_text":
    case "thought":
    case "tool":
    case "tool_group":
    case "todo":
    case "plan":
    case "compact":
    case "empty_turn":
      return CONTROL_ROW_GAP;
    default:
      return "-10px";
  }
}

export function timelineItemSpacing(
  previous: TimelineItem | null,
  current: TimelineItem,
): string {
  if (!previous) {
    return "0";
  }
  if (isAuxiliaryTimelineItem(previous) && isAuxiliaryTimelineItem(current)) {
    return "6px";
  }
  return "16px";
}

export const USER_MESSAGE_SUMMARY_LENGTH = 48;

export function normalizeUserMessageSummary(content: string, emptyLabel: string): string {
  const text = stripUploadAttachmentTokens(content || "")
    .replace(/\s+/g, " ")
    .trim();
  if (!text) {
    return emptyLabel;
  }
  return text.length > USER_MESSAGE_SUMMARY_LENGTH
    ? `${text.slice(0, USER_MESSAGE_SUMMARY_LENGTH)}...`
    : text;
}
