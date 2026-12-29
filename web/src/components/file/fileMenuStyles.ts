import type { CSSProperties } from "react";
import { menuItemStyle } from "../../shared/styles";

export function fileOptionStyle(active: boolean): CSSProperties {
  return {
    ...menuItemStyle, justifyContent: "space-between",
    background: active ? "var(--selection-bg)" : "transparent",
    color: active ? "var(--accent-color)" : "var(--text-primary)",
  };
}

export const fileSpinnerStyle: CSSProperties = {
  width: 12, height: 12, borderRadius: "50%", border: "2px solid currentColor",
  borderRightColor: "transparent", display: "inline-block", animation: "mindfs-update-spin 0.9s linear infinite",
};
