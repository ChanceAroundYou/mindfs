import type { ComponentPropsWithoutRef } from "react";
import { COMPOSER_CHIP_FONT_SIZE } from "../action/composerStyles";

type Props = ComponentPropsWithoutRef<"button"> & {
  tone?: "accent" | "memory" | "warning" | "saving" | "muted";
};

export function AgentStatusChip({ tone = "accent", ...props }: Props) {
  const color = tone === "warning" ? "var(--status-warn-text)"
    : tone === "saving" ? "light-dark(#0f766e, #75bcb3)"
    : tone === "muted" ? "var(--text-secondary)" : "var(--accent-color)";
  const tint = `color-mix(in srgb, ${color} 10%, transparent)`;
  return <button {...props} type="button" aria-haspopup="dialog" style={{
    display: "inline-flex", alignItems: "center", height: 20, padding: "0 8px",
    borderRadius: 999, fontSize: COMPOSER_CHIP_FONT_SIZE, fontWeight: 700,
    lineHeight: 1, whiteSpace: "nowrap", cursor: "pointer",
    ...(tone === "memory" ? {} : {
      color,
      border: tone === "muted" ? "1px solid var(--border-color)" : `1px solid color-mix(in srgb, ${color} 24%, transparent)`,
      background: tone === "muted" ? "var(--mobile-overlay-bg)" : `linear-gradient(${tint}, ${tint}), var(--mobile-overlay-bg)`,
    }),
  }}/>;
}
