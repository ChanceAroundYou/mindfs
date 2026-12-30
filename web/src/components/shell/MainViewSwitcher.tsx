import { BoardIcon } from "../common/ActionIcons";
import React from "react";
import { useI18n } from "../../i18n/index";

export type MainViewMode = "workspace" | "board" | "files" | "chat";

export type MainViewSwitcherProps = {
  value: MainViewMode;
  onChange: (mode: MainViewMode) => void;
  accentColor?: string;
  compact?: boolean;
};

// 左栏底部的四态切换器：主区内容的唯一手动入口（见 docs/archive/specs/main-view-switching-design.md）。
function Glyph({ mode }: { mode: MainViewMode }) {
  const common = { width: 15, height: 15, viewBox: "0 0 24 24", fill: "currentColor", "aria-hidden": true } as const;
  if (mode === "workspace") {
    return (
      <svg {...common}>
        <path d="M4 4h7v7H4zm9 0h7v7h-7zM4 13h7v7H4zm9 0h7v7h-7z" />
      </svg>
    );
  }
  if (mode === "board") return <BoardIcon size={15} />;
  if (mode === "files") {
    return (
      <svg {...common}>
        <path d="M3 6a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v10a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z" />
      </svg>
    );
  }
  return (
    <svg {...common}>
      <path d="M4 4h16a1 1 0 0 1 1 1v11a1 1 0 0 1-1 1H9l-5 4V5a1 1 0 0 1 1-1z" />
    </svg>
  );
}

const MODES: MainViewMode[] = ["workspace", "board", "files", "chat"];
const LABEL_KEYS = {
  workspace: "view.workspace",
  board: "view.board",
  files: "view.files",
  chat: "view.chat",
} as const;

export function MainViewSwitcher({ value, onChange, accentColor, compact = false }: MainViewSwitcherProps) {
  const { t } = useI18n();
  const accent = accentColor || "var(--accent-color)";
  const selectedBackground = compact && accentColor
    ? `color-mix(in srgb, ${accent} 14%, transparent)`
    : "var(--node-row-selected-bg)";
  return (
    <div
      role="tablist"
      aria-label={t("view.switcherLabel")}
      style={{
        flexShrink: 0,
        display: "grid",
        gridTemplateColumns: "repeat(4, minmax(0, 1fr))",
        gap: 2,
        padding: compact ? "0 4px" : 6,
        borderTop: "1px solid var(--border-color)",
        background: "var(--mindfs-panel-bg, transparent)",
      }}
    >
      {MODES.map((mode) => {
        const active = value === mode;
        return (
          <button
            key={mode}
            type="button"
            role="tab"
            aria-selected={active}
            title={t(LABEL_KEYS[mode])}
            onClick={() => onChange(mode)}
            style={{
              display: "flex",
              flexDirection: "column",
              alignItems: "center",
              gap: compact ? 2 : 3,
              justifyContent: "center",
              minHeight: compact ? 44 : undefined,
              padding: compact ? "0 2px" : "6px 2px",
              border: "none",
              borderRadius: 8,
              cursor: "pointer",
              background: active ? selectedBackground : "transparent",
              color: active ? accent : "var(--text-secondary)",
              fontSize: 10,
              fontWeight: 700,
              lineHeight: 1.1,
            }}
          >
            <Glyph mode={mode} />
            <span style={{ whiteSpace: "nowrap" }}>{t(LABEL_KEYS[mode])}</span>
          </button>
        );
      })}
    </div>
  );
}
