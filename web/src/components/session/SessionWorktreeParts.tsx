// 工作区面板的展示部件。拆出来是为了让 SessionWorktreePanel 留在 500 行内，
// 同时把「谁算占用者」这类规则放在能单独测的 sessionWorktreeView 里。
import React from "react";
import { useI18n } from "../../i18n/index";
import type { SessionWorktreeItem } from "../../hooks/useSessionWorktree";
import { sortWorktreeItems, worktreeStatuses, type WorktreeStatus, type WorktreeStatusTone } from "./sessionWorktreeView";

export function CurrentCwd({
  dir,
  branch,
  isWorktree,
  mainLabel,
  worktreeLabel,
  switchHint,
  disabled,
  onSwitchDir,
}: {
  dir: string;
  branch?: string;
  isWorktree: boolean;
  mainLabel: string;
  worktreeLabel: string;
  switchHint: string;
  disabled: boolean;
  onSwitchDir: () => void;
}) {
  // 不加卡片框：会话目录只是两行信息。路径本身就是切换入口 —— 点击弹目录选择器，
  // 不再额外放一个「切换目录」按钮。
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: "6px" }}>
      <div style={{ display: "flex", alignItems: "center", gap: "8px", fontSize: "12px", color: "var(--text-secondary)" }}>
        <span style={badgeStyle(isWorktree)}>{isWorktree ? worktreeLabel : mainLabel}</span>
        {isWorktree && branch ? (
          <span style={{ fontFamily: "ui-monospace, monospace", color: "var(--text-secondary)" }}>{branch}</span>
        ) : null}
      </div>
      <button
        type="button"
        onClick={onSwitchDir}
        disabled={disabled}
        title={switchHint}
        style={{
          alignSelf: "flex-start",
          maxWidth: "100%",
          padding: 0,
          border: "none",
          background: "transparent",
          textAlign: "left",
          fontSize: "12px",
          color: disabled ? "var(--text-secondary)" : "var(--text-primary)",
          fontFamily: "ui-monospace, monospace",
          overflowWrap: "anywhere",
          cursor: disabled ? "not-allowed" : "pointer",
          textDecoration: "underline",
          textDecorationColor: "var(--menu-border)",
          textUnderlineOffset: "2px",
        }}
      >
        {dir}
      </button>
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
  onMerge,
  onDelete,
}: {
  items: SessionWorktreeItem[];
  loading: boolean;
  busy: boolean;
  canRepoint: boolean;
  sessionKey: string;
  onEnter: (item: SessionWorktreeItem) => void;
  onMerge: (item: SessionWorktreeItem) => void;
  onDelete: (item: SessionWorktreeItem) => void;
}) {
  const { t } = useI18n();
  if (loading && items.length === 0) {
    return <Hint>{t("sessionWorktree.loading")}</Hint>;
  }
  const worktrees = sortWorktreeItems(items);
  if (worktrees.length === 0) {
    return <Hint>{t("sessionWorktree.emptyList")}</Hint>;
  }
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: "14px" }}>
      {worktrees.map((item) => {
        const canMerge = canRepoint && item.mergeable && !item.owned_by_task && !!item.branch;
        const canDelete = canRepoint && !item.is_main && !item.owned_by_task;
        const canSwitch = canRepoint && !item.current_cwd;
        const actions: { key: string; label: string; danger: boolean; disabled: boolean; run: () => void }[] = [];
        if (!item.current_cwd) {
          actions.push({
            key: "switch",
            label: t("sessionWorktree.enter"),
            danger: false,
            disabled: !canSwitch || busy,
            run: () => onEnter(item),
          });
        }
        if (!item.is_main && item.branch) {
          actions.push({
            key: "merge",
            label: t("sessionWorktree.merge"),
            danger: false,
            disabled: !canMerge || busy,
            run: () => onMerge(item),
          });
        }
        if (!item.is_main) {
          actions.push({
            key: "delete",
            label: t("sessionWorktree.delete"),
            danger: true,
            disabled: !canDelete || busy,
            run: () => onDelete(item),
          });
        }
        return (
          <div
            key={item.path}
            style={{
              borderRadius: "10px",
              border: item.current_cwd ? "2px solid #2563eb" : "1px solid var(--menu-border)",
              boxShadow: item.current_cwd ? "0 0 0 2px rgba(37, 99, 235, 0.18)" : "none",
              background: "var(--menu-bg)",
              padding: item.current_cwd ? "15px" : "16px",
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
            <div style={{ display: "flex", alignItems: "center", gap: "6px", flexWrap: "wrap" }}>
              {actions.map((action, index) => (
                <React.Fragment key={action.key}>
                  {index > 0 ? <span style={{ color: "var(--text-secondary)", fontSize: "11px" }}>/</span> : null}
                  <button
                    type="button"
                    disabled={action.disabled}
                    onClick={action.run}
                    style={actionLinkStyle(action.danger, action.disabled)}
                  >
                    {action.label}
                  </button>
                </React.Fragment>
              ))}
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
    case "main":
      return t("sessionWorktree.mainBranch");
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

// 操作行是纯文字链接：「切换 / 合入主分支 / 删除」一行读完，不再堆方块按钮。
function actionLinkStyle(danger: boolean, disabled: boolean): React.CSSProperties {
  return {
    height: "auto",
    padding: 0,
    border: "none",
    background: "transparent",
    color: disabled ? "var(--text-secondary)" : danger ? "#dc2626" : "#2563eb",
    fontSize: "12px",
    cursor: disabled ? "not-allowed" : "pointer",
    opacity: disabled ? 0.55 : 1,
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
