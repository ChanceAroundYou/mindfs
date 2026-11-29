// 工作区面板的展示部件。拆出来是为了让 SessionWorktreePanel 留在 500 行内，
// 同时把「谁算占用者」这类规则放在能单独测的 sessionWorktreeView 里。
import React from "react";
import { useI18n } from "../../i18n/index";
import type { SessionWorktreeItem } from "../../hooks/useSessionWorktree";
import { otherWorktreeOwners } from "./sessionWorktreeView";

export function CurrentCwd({
  label,
  dir,
  branch,
  isWorktree,
  mainLabel,
  worktreeLabel,
}: {
  label: string;
  dir: string;
  branch?: string;
  isWorktree: boolean;
  mainLabel: string;
  worktreeLabel: string;
}) {
  return (
    <div
      style={{
        display: "flex",
        flexDirection: "column",
        gap: "6px",
        padding: "14px 16px",
        borderRadius: "10px",
        border: "1px solid var(--menu-border)",
        background: isWorktree ? "rgba(37, 99, 235, 0.08)" : "var(--menu-bg)",
      }}
    >
      <div style={{ display: "flex", alignItems: "center", gap: "8px", fontSize: "12px", color: "var(--text-secondary)" }}>
        <span>{label}</span>
        <span style={badgeStyle(isWorktree)}>{isWorktree ? worktreeLabel : mainLabel}</span>
        {isWorktree && branch ? (
          <span style={{ fontFamily: "ui-monospace, monospace", color: "var(--text-secondary)" }}>{branch}</span>
        ) : null}
      </div>
      <span
        style={{
          fontSize: "12px",
          color: "var(--text-primary)",
          fontFamily: "ui-monospace, monospace",
          overflowWrap: "anywhere",
        }}
      >
        {dir}
      </span>
    </div>
  );
}

export function WorktreeList({
  items,
  loading,
  busy,
  canRepoint,
  sessionKey,
  onEnter,
  onClose,
  onMerge,
}: {
  items: SessionWorktreeItem[];
  loading: boolean;
  busy: boolean;
  canRepoint: boolean;
  sessionKey: string;
  onEnter: (item: SessionWorktreeItem) => void;
  onClose: (item: SessionWorktreeItem) => void;
  onMerge: (item: SessionWorktreeItem) => void;
}) {
  const { t } = useI18n();
  if (loading && items.length === 0) {
    return <Hint>{t("sessionWorktree.loading")}</Hint>;
  }
  const worktrees = items.filter((item) => !item.is_main);
  if (worktrees.length === 0) {
    return <Hint>{t("sessionWorktree.emptyList")}</Hint>;
  }
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: "10px" }}>
      {worktrees.map((item) => {
        const others = otherWorktreeOwners(item.owners, sessionKey);
        const canMerge = canRepoint && item.mergeable && !item.owned_by_task && !!item.branch;
        const canClose = canRepoint && !item.owned_by_task;
        return (
          <div
            key={item.path}
            style={{
              borderRadius: "10px",
              border: item.current_cwd ? "1px solid rgba(37, 99, 235, 0.45)" : "1px solid var(--menu-border)",
              background: "var(--menu-bg)",
              padding: "14px 16px",
              display: "flex",
              flexDirection: "column",
              gap: "8px",
            }}
          >
            <div style={{ display: "flex", alignItems: "center", gap: "8px", flexWrap: "wrap" }}>
              <span style={{ fontFamily: "ui-monospace, monospace", fontSize: "12px", color: "var(--text-primary)" }}>
                {item.branch || t("sessionWorktree.detached")}
              </span>
              {item.current_cwd ? <span style={badgeStyle(true)}>{t("sessionWorktree.current")}</span> : null}
              {item.dirty ? <span style={badgeStyle(false, true)}>{t("sessionWorktree.dirty")}</span> : null}
              {item.merged ? <span style={badgeStyle(false)}>{t("sessionWorktree.merged")}</span> : null}
            </div>
            <span
              style={{
                fontSize: "11px",
                color: "var(--text-secondary)",
                fontFamily: "ui-monospace, monospace",
                overflowWrap: "anywhere",
              }}
            >
              {item.path}
            </span>
            {others.length > 0 ? (
              <span style={{ fontSize: "11px", color: "var(--text-secondary)" }}>
                {t("sessionWorktree.usedBy", {
                  names: others.map((owner) => owner.name || owner.session_key).join("、"),
                })}
              </span>
            ) : null}
            {item.blocked_reason ? (
              <span style={{ fontSize: "11px", color: "#b45309" }}>{item.blocked_reason}</span>
            ) : null}
            <div style={{ display: "flex", gap: "8px", flexWrap: "wrap" }}>
              {!item.current_cwd ? (
                <button
                  type="button"
                  disabled={!canRepoint || busy}
                  onClick={() => onEnter(item)}
                  style={secondaryButtonStyle(!canRepoint || busy)}
                >
                  {t("sessionWorktree.enter")}
                </button>
              ) : null}
              {item.branch ? (
                <button
                  type="button"
                  disabled={!canMerge || busy}
                  onClick={() => onMerge(item)}
                  style={secondaryButtonStyle(!canMerge || busy)}
                >
                  {t("sessionWorktree.merge")}
                </button>
              ) : null}
              <button
                type="button"
                disabled={!canClose || busy}
                onClick={() => onClose(item)}
                style={dangerButtonStyle(!canClose || busy)}
              >
                {t("sessionWorktree.close")}
              </button>
            </div>
          </div>
        );
      })}
    </div>
  );
}

export function Hint({ children }: { children: React.ReactNode }) {
  return (
    <div style={{ fontSize: "12px", color: "var(--text-secondary)", lineHeight: 1.6 }}>{children}</div>
  );
}

function badgeStyle(active: boolean, warn = false): React.CSSProperties {
  const color = warn ? "#b45309" : active ? "#2563eb" : "var(--text-secondary)";
  return {
    borderRadius: "999px",
    border: `1px solid ${color}`,
    color,
    padding: "0 6px",
    fontSize: "10px",
    lineHeight: "16px",
    flexShrink: 0,
  };
}

export function secondaryButtonStyle(disabled: boolean): React.CSSProperties {
  return {
    height: "30px",
    borderRadius: "8px",
    border: "1px solid var(--menu-border)",
    background: "transparent",
    color: "var(--text-primary)",
    padding: "0 12px",
    fontSize: "12px",
    cursor: disabled ? "not-allowed" : "pointer",
    opacity: disabled ? 0.5 : 1,
  };
}

export function dangerButtonStyle(disabled: boolean): React.CSSProperties {
  return {
    height: "30px",
    borderRadius: "8px",
    border: "1px solid rgba(220, 38, 38, 0.4)",
    background: "transparent",
    color: "#dc2626",
    padding: "0 12px",
    fontSize: "12px",
    cursor: disabled ? "not-allowed" : "pointer",
    opacity: disabled ? 0.5 : 1,
  };
}