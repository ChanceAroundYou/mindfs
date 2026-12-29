import type { CSSProperties } from "react";

export const sessionHeaderButton: CSSProperties = {
  width: "34px", height: "34px", minWidth: "34px", border: "none", borderRadius: "8px",
  padding: 0, background: "transparent", color: "var(--text-secondary)", display: "inline-flex",
  alignItems: "center", justifyContent: "center", cursor: "pointer", transition: "all 0.15s ease",
};

export function olderSessionsStyle(loading: boolean): CSSProperties {
  return {
    marginTop: 8, border: "1px solid var(--border-color)", background: "transparent",
    color: "var(--text-secondary)", borderRadius: 8, padding: "8px 10px",
    cursor: loading ? "default" : "pointer", fontSize: 12,
  };
}

export function sessionOverflowStyle(openUp: boolean): CSSProperties {
  return {
    position: "absolute", ...(openUp ? { bottom: "calc(100% + 6px)" } : { top: "calc(100% + 6px)" }),
    right: 0, minWidth: 120, padding: 6, borderRadius: 10, border: "1px solid var(--border-color)",
    background: "var(--menu-bg)", boxShadow: "0 12px 30px rgba(15, 23, 42, 0.14)", zIndex: 20,
  };
}
