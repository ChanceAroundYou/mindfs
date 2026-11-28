import React from "react";

/**
 * 等待提示是否占位。由底部栏与组件内部共用同一判据，避免「槽位显示控件、组件却渲染空」
 * 这类两套条件漂移。
 */
export function hasSessionWaitingIndicator({
  isAwaiting,
  isStreaming,
  isDelegating,
  isAwaitingAnswer,
}: {
  isAwaiting: boolean;
  isStreaming: boolean;
  isDelegating?: boolean;
  isAwaitingAnswer?: boolean;
}): boolean {
  return !!isAwaiting || !!isStreaming || !!isDelegating || !!isAwaitingAnswer;
}

export function SessionViewerWaitingIndicator({
  isAwaiting,
  isStreaming,
  isDelegating,
  isAwaitingAnswer,
  streamStatusText,
  rootColor,
  t,
}: {
  isAwaiting: boolean;
  isStreaming: boolean;
  isDelegating?: boolean;
  isAwaitingAnswer?: boolean;
  streamStatusText?: string;
  rootColor?: string | null;
  t: (key: any) => string;
}) {
  // 空心两档：等回答（轮到你说话）、委托中（等子代理）。优先级都低于自跑 ——
  // 自己在跑时仍走「正在生成/已发送」。
  const delegating = !isAwaiting && !isStreaming && !!isDelegating;
  const awaitingAnswer = !isAwaiting && !isStreaming && !!isAwaitingAnswer;
  const hollow = delegating || awaitingAnswer;
  if (!isAwaiting && !isStreaming && !hollow) return null;
  const awaitingColor = String(rootColor || "").trim() || "var(--accent-color)";
  return (
    <div style={{ display: "flex", alignItems: "center", gap: "2px", fontSize: "10px", lineHeight: "16px", color: "var(--text-secondary)" }}>
      <span
        style={
          hollow
            ? // 与下一行实心版同一个 keyframes（pulse 1s），同一节奏只是空心 ——
              // 在「正在生成」旁边看到同频闪烁的空心点，才读得出「在等」不是「在跑」。
              { width: "8px", height: "8px", borderRadius: "50%", background: "transparent", border: `1.5px solid ${awaitingColor}`, boxSizing: "border-box", animation: "pulse 1s infinite" }
            : { width: "8px", height: "8px", borderRadius: "50%", background: awaitingColor, animation: "pulse 1s infinite" }
        }
      />
      {awaitingAnswer
        ? t("session.awaitingAnswer")
        : delegating
          ? t("session.subagentRunning")
          : isStreaming
            ? streamStatusText || t("session.generating")
            : t("session.sentWaiting")}
    </div>
  );
}
