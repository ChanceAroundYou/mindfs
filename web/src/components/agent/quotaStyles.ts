import type { CSSProperties } from "react";

export const DETAILS_FONT_SIZE = "13px";
export const DETAILS_LINE_HEIGHT = 1.55;

export const quotaErrorStyle: CSSProperties = {
  marginTop: 10, padding: "9px 11px", borderRadius: 9, background: "rgba(220, 38, 38, 0.09)",
  color: "var(--status-bad-text)", fontSize: DETAILS_FONT_SIZE, lineHeight: DETAILS_LINE_HEIGHT, overflowWrap: "anywhere",
};

export const quotaCloseStyle: CSSProperties = {
  height: "var(--control-height-md)", padding: "0 14px", borderRadius: 9,
  border: "1px solid var(--panel-border)", background: "transparent", color: "var(--text-primary)",
  cursor: "pointer", fontSize: DETAILS_FONT_SIZE, fontWeight: 650,
};
