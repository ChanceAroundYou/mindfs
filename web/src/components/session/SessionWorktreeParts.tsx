// 工作区面板的展示部件。拆出来是为了让 SessionWorktreePanel 留在 500 行内，
// 同时把「谁算占用者」这类规则放在能单独测的 sessionWorktreeView 里。
import React from "react";
import { useI18n } from "../../i18n/index";
import type { SessionWorktreeItem } from "../../hooks/useSessionWorktree";
import { showWorktreeOccupancy } from "./sessionWorktreeActions";
import {
  sortWorktreeItems,
  worktreeOccupancy,
  worktreeStatuses,
  type WorktreeStatus,
  type WorktreeStatusTone,
} from "./sessionWorktreeView";

export function CurrentCwd({
  dir,
  branch,
  switchHint,
  disabled,
  onSwitchDir,
}: {
  dir: string;
  branch?: string;
  switchHint: string;
  disabled: boolean;
  onSwitchDir: () => void;
}) {
  // 不加卡片框、不加任何工作树形态的胶囊：会话目录只展示路径与分支这类纯信息。
  // 路径本身就是切换入口 —— 点击弹目录选择器，不再额外放一个「切换目录」按钮。
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: "6px" }}>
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
        }}
      >
        {dir}
      </button>
      {branch ? (
        <span
          style={{
            fontSize: "11px",
            color: "var(--text-secondary)",
            fontFamily: "ui-monospace, monospace",
            overflowWrap: "anywhere",
          }}
        >
          {branch}
        </span>
      ) : null}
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
              {actions.map((action) => (
                <button
                  key={action.key}
                  type="button"
                  disabled={action.disabled}
                  onClick={action.run}
                  style={actionButtonStyle(action.danger, action.disabled)}
                >
                  {action.label}
                </button>
              ))}
            </div>
          </div>
        );
      })}
    </div>
  );
}

// 状态胶囊统一在这里生成：路径下方、按钮上方。分支态一枚，占用最多再一枚。
// 占用胶囊只是入口：具体是谁占用放在点击后的详情里，不把长标题塞进胶囊。
function WorktreeStatusPills({ item, sessionKey }: { item: SessionWorktreeItem; sessionKey: string }) {
  const { t } = useI18n();
  const statuses = worktreeStatuses(item, sessionKey);
  const occupancy = worktreeOccupancy(item, sessionKey);
  return (
    <div style={{ display: "flex", gap: "6px", flexWrap: "wrap" }}>
      {statuses.map((status) =>
        status.key === "occupied" && occupancy ? (
          <button
            key={status.key}
            type="button"
            onClick={() => showWorktreeOccupancy(occupancyDetailMessage(t, occupancy))}
            title={t("sessionWorktree.occupiedDetailHint")}
            style={statusPillStyle(status.tone, true)}
          >
            {statusText(t, status)}
          </button>
        ) : (
          <span key={status.key} style={statusPillStyle(status.tone)}>
            {statusText(t, status)}
          </span>
        ),
      )}
    </div>
  );
}

function occupancyDetailMessage(
  t: ReturnType<typeof useI18n>["t"],
  occupancy: NonNullable<ReturnType<typeof worktreeOccupancy>>,
): string {
  const lines = [t("sessionWorktree.occupiedDetail")];
  if (occupancy.owners.length > 0) {
    lines.push(
      t("sessionWorktree.occupiedDetailSessions", {
        names: occupancy.owners.map((owner) => owner.name || owner.session_key).join("、"),
      }),
    );
  }
  if (occupancy.taskOwned) {
    lines.push(t("sessionWorktree.occupiedDetailTask"));
  }
  return lines.join("\n\n");
}

function statusText(t: ReturnType<typeof useI18n>["t"], status: WorktreeStatus): string {
  let text: string;
  switch (status.key) {
    case "main":
      text = t("sessionWorktree.mainBranch");
      break;
    case "detached":
      text = t("sessionWorktree.detached");
      break;
    case "merged":
      text = t("sessionWorktree.merged");
      break;
    case "conflict":
      text = t("sessionWorktree.conflict");
      break;
    case "unmerged":
      text = t("sessionWorktree.unmerged");
      break;
    case "occupied":
      text = t("sessionWorktree.occupied");
      break;
  }
  // 有改动是分支态的修饰，不再单独成枚：胶囊总数始终不超过两枚。
  return status.dirty ? `${text} · ${t("sessionWorktree.dirty")}` : text;
}

const STATUS_TONES: Record<WorktreeStatusTone, { color: string; background: string }> = {
  success: { color: "#15803d", background: "rgba(21, 128, 61, 0.1)" },
  danger: { color: "#dc2626", background: "rgba(220, 38, 38, 0.1)" },
  ownership: { color: "#7c3aed", background: "rgba(124, 58, 237, 0.1)" },
  neutral: { color: "var(--text-secondary)", background: "rgba(127, 127, 127, 0.08)" },
};

function statusPillStyle(tone: WorktreeStatusTone, interactive = false): React.CSSProperties {
  const palette = STATUS_TONES[tone];
  return {
    borderRadius: "999px",
    border: `1px solid ${palette.color}`,
    background: palette.background,
    color: palette.color,
    padding: "1px 8px",
    fontSize: "10px",
    fontFamily: "inherit",
    lineHeight: "16px",
    maxWidth: "100%",
    overflowWrap: "anywhere",
    cursor: interactive ? "pointer" : "default",
  };
}

export function Hint({ children }: { children: React.ReactNode }) {
  return (
    <div style={{ fontSize: "12px", color: "var(--text-secondary)", lineHeight: 1.6 }}>{children}</div>
  );
}

// 工作树操作是明确按钮，不再用「切换 / 合入主分支 / 删除」这种文字链接串。
function actionButtonStyle(danger: boolean, disabled: boolean): React.CSSProperties {
  return {
    height: "26px",
    padding: "0 10px",
    borderRadius: "7px",
    border: `1px solid ${danger ? "rgba(220, 38, 38, 0.35)" : "var(--menu-border)"}`,
    background: danger ? "rgba(220, 38, 38, 0.06)" : "transparent",
    color: disabled ? "var(--text-secondary)" : danger ? "#dc2626" : "var(--text-primary)",
    fontSize: "11px",
    fontFamily: "inherit",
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
