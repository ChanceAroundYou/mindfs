import React, { useRef, useState } from "react";

// 会话与任务详情共用的「回到底部」按钮。
//
// 外观取自会话浮层（G-KB 之后一直沿用的那一颗）：34px 圆钮、主题色底、白色下箭头。
// 两处必须长得一样，用户才认得出是同一个动作；逻辑（何时显示、怎么收敛）在
// scrollToBottom.ts 与各自的滚动 hook 里，这里只负责外观。

export type ScrollToBottomButtonProps = {
  /** 无障碍名称与 tooltip。 */
  label: string;
  onClick: () => void;
  themeColor?: string;
  testId?: string;
  onJumpToTurn?: () => void;
  jumpToTurnLabel?: string;
};

export function ScrollToBottomButton({
  label,
  onClick,
  themeColor = "var(--accent-color)",
  testId,
  onJumpToTurn, jumpToTurnLabel,
}: ScrollToBottomButtonProps) {
  const gesture = useRef<{ id: number; x: number; y: number; moved: boolean } | null>(null);
  const suppressPointerClick = useRef(false);
  const [pressed, setPressed] = useState(false);
  const [ready, setReady] = useState(false);
  return (
    <button
      type="button"
      data-testid={testId}
      onClick={(event) => {
        // Keyboard and assistive clicks have detail=0 and must remain usable after a drag.
        if (event.detail > 0 && suppressPointerClick.current) {
          suppressPointerClick.current = false;
          return;
        }
        onClick();
      }}
      onPointerDown={(event) => {
        if (!onJumpToTurn || !event.isPrimary || event.button !== 0) return;
        suppressPointerClick.current = false;
        gesture.current = { id: event.pointerId, x: event.clientX, y: event.clientY, moved: false };
        event.currentTarget.setPointerCapture(event.pointerId);
        setPressed(true);
      }}
      onPointerMove={(event) => {
        const g = gesture.current;
        if (!g || g.id !== event.pointerId) return;
        const dx = event.clientX - g.x, dy = event.clientY - g.y;
        if (Math.hypot(dx, dy) > 8) g.moved = true;
        setReady(dy < -32 && -dy > Math.abs(dx));
      }}
      onPointerUp={(event) => {
        const g = gesture.current;
        if (!g || g.id !== event.pointerId) return;
        const dx = event.clientX - g.x, dy = event.clientY - g.y;
        gesture.current = null;
        setPressed(false); setReady(false);
        if (g.moved || Math.hypot(dx, dy) > 8) {
          suppressPointerClick.current = true;
        }
        if (dy < -32 && -dy > Math.abs(dx)) onJumpToTurn?.();
      }}
      onPointerCancel={() => {
        const g = gesture.current;
        gesture.current = null;
        if (g) suppressPointerClick.current = true;
        setPressed(false); setReady(false);
      }}
      onLostPointerCapture={() => {
        const g = gesture.current;
        if (!g) return;
        gesture.current = null;
        suppressPointerClick.current = true;
        setPressed(false); setReady(false);
      }}
      onKeyDown={(event) => { if (event.key === "ArrowUp" && onJumpToTurn) { event.preventDefault(); onJumpToTurn(); } }}
      aria-keyshortcuts={onJumpToTurn ? "ArrowUp" : undefined}
      aria-description={onJumpToTurn ? jumpToTurnLabel : undefined}
      aria-label={label}
      title={onJumpToTurn && jumpToTurnLabel ? [label, jumpToTurnLabel].join(" · ") : label}
      style={{
        position: "relative",
        touchAction: onJumpToTurn ? "none" : undefined,
        display: "inline-flex",
        alignItems: "center",
        justifyContent: "center",
        width: "34px",
        height: "34px",
        border: `1px solid color-mix(in srgb, ${themeColor} 35%, transparent)`,
        background: themeColor,
        color: "#ffffff",
        borderRadius: "999px",
        boxShadow: "0 8px 24px rgba(15, 23, 42, 0.14)",
        cursor: "pointer",
        fontSize: "12px",
        whiteSpace: "nowrap",
      }}
    >
      {pressed && <span aria-hidden="true" className={`mindfs-jump-turn-hint${ready ? " is-ready" : ""}`}><svg width="18" height="24" viewBox="0 0 18 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round"><path d="m3 11 6-6 6 6M3 19l6-6 6 6" /></svg></span>}
      <style>{`.mindfs-jump-turn-hint{position:absolute;bottom:100%;font-size:20px;line-height:10px;color:${themeColor};pointer-events:none;animation:mindfs-jump-hint .8s ease-in-out infinite}.mindfs-jump-turn-hint.is-ready{scale:1.25;filter:brightness(1.15)}@keyframes mindfs-jump-hint{0%,100%{transform:translateY(0);opacity:.65}50%{transform:translateY(-5px);opacity:1}}@media(prefers-reduced-motion:reduce){.mindfs-jump-turn-hint{animation:none}}`}</style>
      <svg
        xmlns="http://www.w3.org/2000/svg"
        width="16"
        height="16"
        viewBox="0 0 24 24"
        fill="none"
        stroke="currentColor"
        strokeWidth="2.5"
        strokeLinecap="round"
        strokeLinejoin="round"
        aria-hidden="true"
      >
        <path d="M12 5v14" />
        <path d="m19 12-7 7-7-7" />
      </svg>
    </button>
  );
}
