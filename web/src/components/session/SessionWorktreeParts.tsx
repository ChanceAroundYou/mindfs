// 工作区面板的展示部件。拆出来是为了让 SessionWorktreePanel 留在 500 行内，
// 同时把「谁算占用者」这类规则放在能单独测的 sessionWorktreeView 里。
import React from "react";
import { useI18n } from "../../i18n/index";
import type { SessionWorktreeItem } from "../../hooks/useSessionWorktree";
import { showWorktreeOccupancy } from "./sessionWorktreeActions";
import {
  sortWorktreeItems,
  worktreeMergeMode,
  worktreeOccupancy,
  worktreePathSegments,
  worktreeStatuses,
  type WorktreeStatus,
  type WorktreeStatusTone,
} from "./sessionWorktreeView";

export function CurrentCwd({
  dir,
  branch,
  branchHint,
  switchHint,
  disabled,
  onSegment,
}: {
  dir: string;
  branch?: string;
  branchHint?: string;
  switchHint: string;
  disabled: boolean;
  onSegment: (path: string) => void;
}) {
  // 输入框式面包屑：外层是一条和输入框同高的框，里面每级目录都是按钮。
  // 点击某级就从该级开始向下浏览，不再先弹全屏选路径窗口。
  const segments = worktreePathSegments(dir);
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: "5px" }}>
      <div
        title={switchHint}
        style={{
          display: "flex",
          alignItems: "center",
          gap: "4px",
          minHeight: "30px",
          maxWidth: "100%",
          padding: "4px 8px",
          border: "1px solid var(--border-color)",
          borderRadius: "7px",
          background: "var(--input-bg, transparent)",
          overflowX: "auto",
          whiteSpace: "nowrap",
          fontFamily: "ui-monospace, monospace",
          fontSize: "12px",
          opacity: disabled ? 0.6 : 1,
        }}
      >
        <span style={{ color: "var(--text-secondary)" }}>&gt;</span>
        {segments.map((segment, index) => (
          <React.Fragment key={segment.path}>
            {index > 0 ? <span style={{ color: "var(--text-secondary)" }}>&gt;</span> : null}
            <button
              type="button"
              onClick={() => onSegment(segment.path)}
              disabled={disabled}
              title={switchHint}
              style={{
                padding: "1px 2px",
                border: "none",
                borderRadius: "4px",
                background: "transparent",
                color: index === segments.length - 1 ? "var(--text-primary)" : "var(--text-secondary)",
                fontFamily: "inherit",
                fontSize: "inherit",
                cursor: disabled ? "not-allowed" : "pointer",
                flexShrink: 0,
              }}
            >
              {segment.label}
            </button>
          </React.Fragment>
        ))}
      </div>
      {branch ? (
        <span
          title={branchHint}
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
    <div style={{ display: "flex", flexDirection: "column", gap: "8px" }}>
      {worktrees.map((item) => {
        const mergeMode = worktreeMergeMode(item);
        const canMerge = mergeMode !== "unavailable" && !item.owned_by_task;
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
            // 冲突时仍然可点：点击不是直接 merge，而是让 agent 按 upstream-merge
            // 的逐 hunk 规则解冲突。只有真正不可合并或任务占用时才禁用。
            disabled: !canMerge || busy || (!canRepoint && mergeMode !== "conflict"),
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
              borderRadius: "8px",
              border: item.current_cwd
                ? "2px solid color-mix(in srgb, var(--accent-color) 58%, var(--menu-border))"
                : "1px solid var(--menu-border)",
              background: item.current_cwd
                ? "color-mix(in srgb, var(--accent-color) 4%, var(--menu-bg))"
                : "var(--menu-bg)",
              padding: item.current_cwd ? "10px" : "11px",
              display: "flex",
              flexDirection: "column",
              gap: "7px",
            }}
          >
            <div style={{ display: "flex", alignItems: "center", gap: "6px", flexWrap: "wrap" }}>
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
          <span key={status.key} title={statusHint(t, status)} style={statusPillStyle(status.tone)}>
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

function statusHint(t: ReturnType<typeof useI18n>["t"], status: WorktreeStatus): string | undefined {
  return status.key === "detached" ? t("sessionWorktree.detachedHint") : undefined;
}

const STATUS_TONES: Record<WorktreeStatusTone, { color: string; background: string }> = {
  success: {
    color: "var(--status-ok)",
    background: "color-mix(in srgb, var(--status-ok) 9%, transparent)",
  },
  danger: {
    color: "var(--status-bad)",
    background: "color-mix(in srgb, var(--status-bad) 8%, transparent)",
  },
  ownership: {
    color: "var(--accent-color)",
    background: "color-mix(in srgb, var(--accent-color) 9%, transparent)",
  },
  neutral: {
    color: "var(--text-secondary)",
    background: "color-mix(in srgb, var(--text-secondary) 8%, transparent)",
  },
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
    height: "22px",
    padding: "0 8px",
    borderRadius: "6px",
    border: `1px solid ${danger ? "color-mix(in srgb, var(--status-bad) 34%, var(--menu-border))" : "var(--menu-border)"}`,
    background: danger ? "color-mix(in srgb, var(--status-bad) 6%, transparent)" : "transparent",
    color: disabled ? "var(--text-secondary)" : danger ? "var(--status-bad)" : "var(--text-primary)",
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
