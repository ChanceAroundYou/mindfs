import { projectAccentStyle } from "../../shared/styles";
import { ComposerAccent } from "../../layout/ComposerAccent";
import { usePreviewDialog } from "../../hooks/usePreviewDialog";
import { useContext, useRef, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { useBackLayer } from "../../hooks/useBackLayer";

type Props = {
  titleId: string;
  width: number;
  maxHeight?: number;
  busy?: boolean;
  onClose: () => void;
  children: ReactNode;
};

export function AgentStatusDialog({ titleId, width, maxHeight = 680, busy, onClose, children }: Props) {
  const accent = useContext(ComposerAccent);
  const panel = useRef<HTMLDialogElement>(null);
  const dismiss = () => { if (!busy) onClose(); };
  useBackLayer(true, dismiss);
  usePreviewDialog(panel);
  if (typeof document === "undefined") return null;
  return createPortal(
    <dialog ref={panel} aria-labelledby={titleId} aria-modal="true"
      onCancel={event => { event.preventDefault(); dismiss(); }}
       onMouseDown={event => { if (event.target === event.currentTarget) dismiss(); }}
      style={{ ...projectAccentStyle(accent), position: "fixed", inset: 0, margin: 0, width: "100%", height: "100%", maxWidth: "none", maxHeight: "none", border: 0, boxSizing: "border-box", color: "var(--text-primary)", display: "grid", placeItems: "center",
        padding: 16, background: "rgba(15, 23, 42, 0.44)", backdropFilter: "blur(5px)" }}>
      <div
        style={{ width: `min(${width}px, calc(100vw - 32px))`, maxHeight: `min(${maxHeight}px, calc(100dvh - 40px))`,
          overflowY: "auto", borderRadius: 16, border: "1px solid var(--panel-border)",
          background: "var(--panel-bg)", boxShadow: "0 24px 70px rgba(15, 23, 42, 0.28)",
          padding: 20, boxSizing: "border-box" }}>
        {children}
      </div>
    </dialog>, document.body,
  );
}
