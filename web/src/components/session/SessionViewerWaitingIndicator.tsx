import React, { useEffect, useState } from "react";
import type { SessionActivity } from "../../shared/sessionActivity";

/**
 * 尾行的本地化状态完整展示。streamStatusText 来自 harness
 * 事件（`event.data.message`），可能是长句；超长时保留前 6 个字加省略号。
 */
export function shortenWaitingText(value: string): string {
  const trimmed = String(value || "").trim();
  const chars = Array.from(trimmed);
  return chars.length <= 7 ? trimmed : `${chars.slice(0, 6).join("")}…`;
}

/**
 * 等待提示是否占位。由底部栏与组件内部共用同一判据，避免「槽位显示控件、组件却渲染空」
 * 这类两套条件漂移。
 */
export function hasSessionWaitingIndicator({
  isAwaiting,
  isStreaming,
  isDelegating,
  isAwaitingAnswer,
  isBackgroundActive,
}: {
  isAwaiting: boolean;
  isStreaming: boolean;
  isDelegating?: boolean;
  isAwaitingAnswer?: boolean;
  isBackgroundActive?: boolean;
}): boolean {
  return !!isAwaiting || !!isStreaming || !!isDelegating || !!isAwaitingAnswer || !!isBackgroundActive;
}

export function SessionViewerWaitingIndicator({
  isAwaiting,
  isStreaming,
  isDelegating,
  isAwaitingAnswer,
  isBackgroundActive,
  streamStatusText,
  sending,
  activity,
  rootColor,
  t,
}: {
  isAwaiting: boolean;
  isStreaming: boolean;
  isDelegating?: boolean;
  isAwaitingAnswer?: boolean;
  isBackgroundActive?: boolean;
  streamStatusText?: string;
  sending?: boolean;
  activity?: SessionActivity;
  rootColor?: string | null;
  t: (key: any) => string;
}) {
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    if (!activity?.wake_at_ms || activity.kind !== "scheduled_wait") return;
    setNow(Date.now());
    const timer = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, [activity?.kind, activity?.wake_at_ms]);
  // 空心两档：等回答（轮到你说话）、委托中（等子代理）。优先级都低于自跑 ——
  // 自己在跑时仍走「生成中/等待响应」。
  const delegating = !isAwaiting && !isStreaming && !!isDelegating;
  const awaitingAnswer = !isAwaiting && !isStreaming && !!isAwaitingAnswer;
  const background = !isAwaiting && !isStreaming && !delegating && !awaitingAnswer && !!isBackgroundActive;
  // Timer waits and generic waits mean the agent is parked until a wake/event,
  // so they use the hollow state even while the session pending flag remains set.
  const parked = activity?.kind === "scheduled_wait" || activity?.kind === "waiting";
  const hollow = delegating || awaitingAnswer || background || parked;
  if (!isAwaiting && !isStreaming && !hollow) return null;
  const label = awaitingAnswer
    ? t("session.awaitingAnswer")
    : delegating
      ? t("session.subagentRunning")
      : background
        ? t("session.backgroundActivity")
      : sending
        ? t("session.sending")
        : activity
          ? t(`session.activity.${activity.kind}`)
          : isStreaming
            ? shortenWaitingText(streamStatusText || "") || t("session.generating")
            : t("session.sentWaiting");
  const awaitingColor = String(rootColor || "").trim() || "var(--accent-color)";
  return (
    <div role="status" style={{ display: "flex", alignItems: "center", gap: "4px", fontSize: "10px", lineHeight: "16px", whiteSpace: "nowrap", color: "var(--text-secondary)" }}>
      <span
        style={
          hollow
            ? // 与下一行实心版同一个 keyframes（pulse 1s），同一节奏只是空心 ——
              // 在「生成中」旁边看到同频闪烁的空心点，才读得出「在等」不是「在跑」。
              { width: "8px", height: "8px", borderRadius: "50%", background: "transparent", border: `1.5px solid ${awaitingColor}`, boxSizing: "border-box", animation: "pulse 1s infinite" }
            : { width: "8px", height: "8px", borderRadius: "50%", background: awaitingColor, animation: "pulse 1s infinite" }
        }
      />
      {label}
      {!hollow && !sending && activity?.subagent_dispatched && activity.kind !== "subagent_dispatched" ? <span> · {t("session.activity.subagent_dispatched")}</span> : null}
      {isAwaitingAnswer && !awaitingAnswer ? <span> · {t("session.awaitingAnswer")}</span> : null}
      {activity?.kind === "scheduled_wait" && activity.wake_at_ms ? (
        <span>{activity.wake_at_ms <= now ? t("session.activity.confirming") : `${formatRemaining(activity.wake_at_ms - now)} · ${t("session.activity.estimatedWake")} ${new Date(activity.wake_at_ms).toLocaleTimeString()}`}</span>
      ) : null}
    </div>
  );
}

export function formatRemaining(ms: number): string {
  const seconds = Math.max(0, Math.ceil(ms / 1000));
  const hours = Math.floor(seconds / 3600);
  const minutes = Math.floor(seconds % 3600 / 60);
  return hours ? `${hours}:${String(minutes).padStart(2, "0")}:${String(seconds % 60).padStart(2, "0")}` : `${minutes}:${String(seconds % 60).padStart(2, "0")}`;
}
