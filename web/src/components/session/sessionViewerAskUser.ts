import type { TimelineItem } from "../../hooks/useSessionStream";
import { getAskUserQuestions } from "./AskUserQuestionCard";

/**
 * 找当前仍可回答的那一问。
 *
 * `askWaiting` 必须来自会话行持久化的 `aux_flags.ask_user_waiting`（列表问号徽标的
 * 同一数据源），不能用进程内的 pending：服务重启 / 页面刷新后 pending 会丢，
 * 但徽标仍是亮的，于是列表显示「有 ask」、卡片却 Closed 且不可提交（2026-11-29）。
 *
 * 扫描只认 tool_call 自身的 status；不再遇到 user_text/assistant_text 就放弃 ——
 * 用户可能先用一句话追问，问题本身仍然没有答案，卡片必须保持可操作。
 */
export function findActiveAskUserCallId(timeline: TimelineItem[], askWaiting: boolean): string {
  if (!askWaiting) return "";
  for (let i = timeline.length - 1; i >= 0; i -= 1) {
    const item = timeline[i];
    if (item.type !== "tool") continue;
    const toolCall = item.toolCall || {};
    const kind = `${toolCall.kind || ""}`.toLowerCase();
    const status = `${toolCall.status || ""}`.toLowerCase();
    if (kind !== "ask_user" || !["running", "pending", "in_progress"].includes(status)) continue;
    if (getAskUserQuestions(toolCall).length === 0) continue;
    return toolCall.callId || (typeof toolCall.meta?.toolUseId === "string" ? toolCall.meta.toolUseId : "");
  }
  return "";
}
