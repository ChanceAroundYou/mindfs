// 工作区面板的展示部件。拆出来是为了让 SessionWorktreePanel 留在 500 行内，
// 同时把「谁算占用者」这类规则放在能单独测的 sessionWorktreeView 里。
import React from "react";
import { useI18n } from "../../i18n/index";
import type { SessionWorktreeItem } from "../../hooks/useSessionWorktree";
import { worktreeStatuses, type WorktreeStatus, type WorktreeStatusTone } from "./sessionWorktreeView";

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
  onDelete,
}: {
  items: SessionWorktreeItem[];
  loading: boolean;
  busy: boolean;
  canRepoint: boolean;
  sessionKey: string;
  onEnter: (item: SessionWorktreeItem) => void;
  onClose: (item: SessionWorktreeItem) => void;
  onMerge: (item: SessionWorktreeItem) => void;
  onDelete: (item: SessionWorktreeItem) => void;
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
    <div style={{ display: "flex", flexDirection: "column", gap: "14px" }}>
      {worktrees.map((item) => {
        const canMerge = canRepoint && item.mergeable && !item.owned_by_task && !!item.branch;
        const canClose = canRepoint && !item.owned_by_task;
        return (
          <div
            key={item.path}
            style={{
              borderRadius: "10px",
              border: item.current_cwd ? "1px solid rgba(37, 99, 235, 0.45)" : "1px solid var(--menu-border)",
              background: "var(--menu-bg)",
              padding: "16px",
              display: "flex",
              flexDirection: "column",
              gap: "10px",
            }}
          >
            <div style={{ display: "flex", alignItems: "center", gap: "8px", flexWrap: "wrap" }}>
              <span style={{ fontFamily: "ui-monospace, monospace", fontSize: "12px", color: "var(--text-primary)" }}>
                {item.branch || "—"}
              </span>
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
            <WorktreeStatusPills item={item} sessionKey={sessionKey} />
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
              <button
                type="button"
                disabled={!canClose || busy}
                onClick={() => onDelete(item)}
                style={purgeButtonStyle(!canClose || busy)}
              >
                {t("sessionWorktree.delete")}
              </button>
            </div>
          </div>
        );
      })}
    </div>
  );
}

// 状态胶囊统一在这里生成：路径下方、按钮上方。每个条目至少一枚分支态。
function WorktreeStatusPills({ item, sessionKey }: { item: SessionWorktreeItem; sessionKey: string }) {
  const { t } = useI18n();
  const statuses = worktreeStatuses(item, sessionKey);
  return (
    <div style={{ display: "flex", gap: "6px", flexWrap: "wrap" }}>
      {statuses.map((status) => (
        <span key={status.key} style={statusPillStyle(status.tone)}>
          {statusText(t, status)}
        </span>
      ))}
    </div>
  );
}

function statusText(t: ReturnType<typeof useI18n>["t"], status: WorktreeStatus): string {
  switch (status.key) {
    case "current":
      return t("sessionWorktree.current");
    case "detached":
      return t("sessionWorktree.detached");
    case "merged":
      return t("sessionWorktree.merged");
    case "conflict":
      return t("sessionWorktree.conflict");
    case "unmerged":
      return t("sessionWorktree.unmerged");
    case "dirty":
      return t("sessionWorktree.dirty");
    case "occupied":
      return t("sessionWorktree.occupied", status.params);
    case "task":
      return t("sessionWorktree.task");
  }
}

const STATUS_TONES: Record<WorktreeStatusTone, { color: string; background: string }> = {
  info: { color: "#2563eb", background: "rgba(37, 99, 235, 0.1)" },
  success: { color: "#15803d", background: "rgba(21, 128, 61, 0.1)" },
  warning: { color: "#b45309", background: "rgba(180, 83, 9, 0.1)" },
  danger: { color: "#dc2626", background: "rgba(220, 38, 38, 0.1)" },
  ownership: { color: "#7c3aed", background: "rgba(124, 58, 237, 0.1)" },
  neutral: { color: "var(--text-secondary)", background: "rgba(127, 127, 127, 0.08)" },
};

function statusPillStyle(tone: WorktreeStatusTone): React.CSSProperties {
  const palette = STATUS_TONES[tone];
  return {
    borderRadius: "999px",
    border: `1px solid ${palette.color}`,
    background: palette.background,
    color: palette.color,
    padding: "1px 8px",
    fontSize: "10px",
    lineHeight: "16px",
    maxWidth: "100%",
    overflowWrap: "anywhere",
  };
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

// 物理删除比「移除」更危险：实心红，和描边的移除按钮一眼能分开。
export function purgeButtonStyle(disabled: boolean): React.CSSProperties {
  return {
    height: "30px",
    borderRadius: "8px",
    border: "1px solid #b91c1c",
    background: "#b91c1c",
    color: "#fff",
    padding: "0 12px",
    fontSize: "12px",
    cursor: disabled ? "not-allowed" : "pointer",
    opacity: disabled ? 0.5 : 1,
  };
}
