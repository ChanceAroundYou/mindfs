import type React from "react";

export function buildUserMetaButtonStyle(themeColor: string): React.CSSProperties {
  return {
    width: "18px", height: "18px", border: "none", background: "transparent",
    padding: 0, margin: 0, color: themeColor, cursor: "pointer", fontSize: "14px",
    fontWeight: 800, lineHeight: 1, opacity: 1, display: "inline-flex",
    alignItems: "center", justifyContent: "center", borderRadius: "6px", flexShrink: 0,
  };
}

export const sessionViewerAnimationStyles = `
  [data-restoring-reading] { opacity: 0; }
  [data-restoring-reading] * { pointer-events: none !important; }
  div:has(> [data-restoring-reading])::after {
    content: ""; position: absolute; top: 50%; left: 50%; pointer-events: none;
    width: 16px; height: 16px; margin: -9px; border: 2px solid currentColor;
    border-right-color: transparent; border-radius: 50%; opacity: 0;
    animation: spin 0.8s linear infinite, readingDelay 0.15s 0.25s forwards;
  }
  @keyframes readingDelay { to { opacity: 0.45; } }
  @keyframes pulse {
    0%, 100% { opacity: 1; }
    50% { opacity: 0.5; }
  }
  @keyframes sessionLoadingPulse {
    0% { background-position: 100% 0; opacity: 0.7; }
    50% { opacity: 1; }
    100% { background-position: -100% 0; opacity: 0.7; }
  }
  @keyframes spin {
    to { transform: rotate(360deg); }
  }
`;
