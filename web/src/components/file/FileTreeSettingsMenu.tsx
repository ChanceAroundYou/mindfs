import React from "react";
import type { I18nContextValue } from "../../i18n/index";
import { DIRECTORY_SORT_OPTIONS, type DirectorySortMode } from "../../shared/directorySort";
import { DIRECTORY_SORT_LABEL_KEYS } from "./fileTreeMenuOptions";
import { FileTreeSortOptions } from "./FileTreeSortOptions";
import { fileTreeMenuButtonStyle, ChevronRight } from "./icons";

type FileTreeSettingsMenuProps = {
  t: I18nContextValue["t"];
  sortMode?: DirectorySortMode;
  onSortModeChange?: (mode: DirectorySortMode) => void;
  onOpenSettings: () => void;
  onOpenAgentConfig?: () => void;
  onCloseMenu: () => void;
};

function SettingsIcon() {
  return (
    <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.9" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <circle cx="12" cy="12" r="3" />
      <path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 0 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 0 1-4 0v-.09a1.65 1.65 0 0 0-1.08-1.51 1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 0 1-2.83-2.83l.06-.06A1.65 1.65 0 0 0 4.6 15a1.65 1.65 0 0 0-1.51-1H3a2 2 0 0 1 0-4h.09A1.65 1.65 0 0 0 4.6 8.91a1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 0 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33H9a1.65 1.65 0 0 0 1-1.51V3a2 2 0 0 1 4 0v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 0 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82V9a1.65 1.65 0 0 0 1.51 1H21a2 2 0 0 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1z" />
    </svg>
  );
}

function SortIcon() {
  return (
    <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.9" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M7 4v16" />
      <path d="M4 7l3-3 3 3" />
      <path d="M17 20V4" />
      <path d="M14 17l3 3 3-3" />
    </svg>
  );
}

function AgentIcon() {
  return (
    <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.9" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <rect x="4" y="7" width="16" height="12" rx="3" />
      <path d="M12 3v4" />
      <circle cx="9" cy="13" r="1" />
      <circle cx="15" cy="13" r="1" />
      <path d="M9 16h6" />
    </svg>
  );
}

export function FileTreeSettingsMenu({ t, sortMode, onSortModeChange, onOpenSettings, onOpenAgentConfig, onCloseMenu }: FileTreeSettingsMenuProps) {
  const [sortOpen, setSortOpen] = React.useState(false);
  const activeSort = sortMode ?? "name-asc";
  const sortLabel = (mode: DirectorySortMode): string => {
    const key = DIRECTORY_SORT_LABEL_KEYS[mode];
    return key ? t(key) : t("directory.defaultSort");
  };
  return (
    <>
      <button
        type="button"
        onClick={() => setSortOpen((open) => !open)}
        aria-expanded={sortOpen}
        style={fileTreeMenuButtonStyle}
      >
        <SortIcon />
        <span style={{ flex: 1 }}>{t("fileTree.globalSort")}</span>
        <span style={{ color: "var(--text-secondary)", fontSize: "11px" }}>{sortLabel(activeSort)}</span>
        <ChevronRight isOpen={sortOpen} />
      </button>
      <FileTreeSortOptions
        open={sortOpen}
        options={DIRECTORY_SORT_OPTIONS}
        value={activeSort}
        onChange={onSortModeChange}
        closeMenus={() => setSortOpen(false)}
        sortLabel={sortLabel}
      />
      <button
        type="button"
        onClick={() => {
          onCloseMenu();
          onOpenAgentConfig?.();
        }}
        style={fileTreeMenuButtonStyle}
        disabled={!onOpenAgentConfig}
      >
        <AgentIcon />
        <span style={{ flex: 1 }}>{t("fileTree.agentConfigModels")}</span>
        <ChevronRight isOpen={false} />
      </button>
      <button
        type="button"
        onClick={() => {
          onCloseMenu();
          onOpenSettings();
        }}
        style={fileTreeMenuButtonStyle}
      >
        <SettingsIcon />
        <span style={{ flex: 1 }}>{t("settings.all")}</span>
        <ChevronRight isOpen={false} />
      </button>
    </>
  );
}