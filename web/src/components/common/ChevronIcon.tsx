import React from "react";

/** 树节点放在名称前，独立展开项与选择器放在文字后。方向由控件自身的展开状态决定。 */
export function ChevronIcon({ open, size = 12, color }: { open: boolean; size?: number; color?: string }) {
  return (
    <svg
      xmlns="http://www.w3.org/2000/svg"
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2.5"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
      style={{
        color,
        flexShrink: 0,
        transform: open ? "rotate(90deg)" : "rotate(0deg)",
        transition: "transform 150ms ease",
      }}
    >
      <path d="m9 6 6 6-6 6" />
    </svg>
  );
}

/** Native details owns its state, including keyboard and find-in-page expansion. */
export function DisclosureSummary({ children, style, tree = false }: React.PropsWithChildren<{
  tree?: boolean;
  style?: React.CSSProperties;
}>) {
  const icon = <span className="mindfs-details-arrow"><ChevronIcon open={false} /></span>;
  return (
    <summary className="mindfs-disclosure" style={{ display: "flex", alignItems: "center", gap: 6, ...style }}>
      {tree && icon}
      {children}
      {!tree && icon}
    </summary>
  );
}
