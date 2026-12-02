import React from "react";
import { ChevronIcon } from "../common/ChevronIcon";

// 节点面板与单行组件共用的尺寸常量与图标；拆出来是为了让两个文件都留在 500 行内。

export const PANEL_STYLE: React.CSSProperties = {
  position: "absolute",
  top: "calc(100% + 6px)",
  left: "8px",
  right: "8px",
  zIndex: 35,
  padding: "12px",
  borderRadius: 12,
  border: "1px solid var(--border-color)",
  background: "var(--menu-bg)",
  boxShadow: "0 12px 30px rgba(15,23,42,0.14)",
  display: "flex",
  flexDirection: "column",
  gap: 10,
  maxHeight: 440,
  overflow: "auto",
};

export const EMBEDDED_PANEL_STYLE: React.CSSProperties = {
  position: "relative",
  padding: "12px",
  borderRadius: 12,
  border: "1px solid var(--border-color)",
  background: "var(--menu-bg)",
  display: "flex",
  flexDirection: "column",
  gap: 10,
  overflow: "visible",
};

export const INPUT_STYLE: React.CSSProperties = {
  width: "100%",
  borderRadius: 8,
  border: "1px solid var(--border-color)",
  padding: "8px 10px",
  fontSize: 12,
  boxSizing: "border-box",
};

export const NODE_ROW_STYLE: React.CSSProperties = {
  display: "flex",
  flexDirection: "column",
  gap: 6,
  border: "1px solid var(--border-color)",
  borderRadius: 10,
  padding: "8px 10px",
};

export const NODE_NAME_STYLE: React.CSSProperties = {
  minWidth: 0,
  fontSize: 12,
  fontWeight: 600,
  overflow: "hidden",
  textOverflow: "ellipsis",
  whiteSpace: "nowrap",
};

export const META_STYLE: React.CSSProperties = {
  fontSize: 11,
  color: "var(--text-secondary)",
  overflowWrap: "anywhere",
};

export function MoveIcon({ direction }: { direction: "up" | "down" }): React.ReactElement {
  return (
    <span
      style={{
        display: "inline-flex",
        transform: direction === "up" ? "rotate(-90deg)" : "rotate(90deg)",
      }}
    >
      <ChevronIcon open={false} size={12} />
    </span>
  );
}

export function PromoteIcon(): React.ReactElement {
  return (
    <svg
      width="13"
      height="13"
      viewBox="0 0 16 16"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.6"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      <path d="M8 14V3" />
      <path d="M3.5 7.5 8 3l4.5 4.5" />
      <path d="M3 14h10" />
    </svg>
  );
}