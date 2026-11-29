import type { TimelineItem } from "../../hooks/useSessionStream";
import { getAskUserQuestions } from "./AskUserQuestionCard";

/**
 * 找当前仍可回答的那一问。
 *
 * 判据只看时间线上的 ask_user 工具调用：status 仍是 running/pending/in_progress，
 * 且没有落盘 answers。会话行的 `aux_flags.ask_user_waiting` 不能当判据 —— 回合
 * 结束、新一轮用户消息都会把它清成 false（2026-11-30 用户反馈：ask 还卡着，
 * 卡片却显示已关闭）；进程内 pending 刷新/重启后也会丢。工具调用自身的
 * status/answers 才是「是否还在等回答」的权威事实。
 *
 * 扫描只认 tool_call 自身；不再遇到 user_text/assistant_text 就放弃 —— 用户
 * 可能先用一句话追问，问题本身仍然没有答案，卡片必须保持可操作。
 */
export function findActiveAskUserCallId(timeline: TimelineItem[]): string {
  for (let i = timeline.length - 1; i >= 0; i -= 1) {
    const item = timeline[i];
    if (item.type !== "tool") continue;
    const toolCall = item.toolCall || {};
    const kind = `${toolCall.kind || ""}`.toLowerCase();
    const status = `${toolCall.status || ""}`.toLowerCase();
    if (kind !== "ask_user" || !["running", "pending", "in_progress"].includes(status)) continue;
    if (getAskUserQuestions(toolCall).length === 0) continue;
    const answers = toolCall.meta?.answers;
    if (answers && typeof answers === "object" && Object.keys(answers as Record<string, unknown>).length > 0) {
      continue;
    }
    return toolCall.callId || (typeof toolCall.meta?.toolUseId === "string" ? toolCall.meta.toolUseId : "");
  }
  return "";
}
