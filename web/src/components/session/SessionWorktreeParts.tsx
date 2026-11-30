// 工作区面板的展示部件。拆出来是为了让 SessionWorktreePanel 留在 500 行内，
// 同时把「谁算占用者」这类规则放在能单独测的 sessionWorktreeView 里。
import React from "react";
import { useI18n } from "../../i18n/index";
import type { SessionWorktreeItem } from "../../hooks/useSessionWorktree";
import { PathBreadcrumb } from "../file/PathBreadcrumb";
import { showWorktreeOccupancy } from "./sessionWorktreeActions";
import {
  sortWorktreeItems,
  worktreeMergeAction,
  worktreeMergeMode,
  worktreeOccupancy,
  worktreePathSegments,
  worktreeStatuses,
  type WorktreeMergeAction,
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
  const { t } = useI18n();
  // 直接用项目里已有的紧凑面包屑：上箭头 + `... > 段 > 段`，不另画输入框。
  // 每级都是跳转入口，点哪级就从哪级展开下面的目录列表。
  const segments = worktreePathSegments(dir);
  const parent =
    segments.length > 1
      ? segments[segments.length - 2].path
      : dir.startsWith("/")
        ? "/"
        : "";
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: "5px", minWidth: 0 }}>
      <div
        title={switchHint}
        style={{
          display: "flex",
          alignItems: "center",
          gap: "4px",
          minWidth: 0,
          opacity: disabled ? 0.6 : 1,
        }}
      >
        <button
          type="button"
          disabled={!parent || disabled}
          onClick={() => onSegment(parent)}
          aria-label={t("projectAdd.goUp")}
          title={t("projectAdd.goUp")}
          style={{
            border: "none",
            background: "transparent",
            padding: 0,
            color: "var(--text-secondary)",
            cursor: parent && !disabled ? "pointer" : "default",
            opacity: parent && !disabled ? 1 : 0.35,
            display: "inline-flex",
            alignItems: "center",
            flexShrink: 0,
          }}
        >
          <svg
            width="13"
            height="13"
            viewBox="0 0 24 24"
            fill="none"
            stroke="currentColor"
            strokeWidth="2.5"
            strokeLinecap="round"
            strokeLinejoin="round"
          >
            <polyline points="18 15 12 9 6 15" />
          </svg>
        </button>
        <PathBreadcrumb path={dir} onNavigate={onSegment} />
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
        const mergeAction = worktreeMergeAction(item, canRepoint);
        const canDelete = canRepoint && !item.is_main && !item.owned_by_task;
        const canSwitch = canRepoint && !item.current_cwd;
        const actions: {
          key: string;
          label: string;
          title: string;
          danger: boolean;
          disabled: boolean;
          run: () => void;
        }[] = [];
        if (!item.current_cwd) {
          actions.push({
            key: "switch",
            label: t("sessionWorktree.enter"),
            title: t("sessionWorktree.enterHint"),
            danger: false,
            disabled: !canSwitch || busy,
            run: () => onEnter(item),
          });
        }
        if (mergeAction.visible) {
          actions.push({
            key: "merge",
            label: t("sessionWorktree.merge"),
            title: mergeActionHint(t, mergeAction),
            danger: false,
            // 冲突仍然可点：点击不是直接 merge，而是让 agent 按 upstream-merge
            // 的逐 hunk 规则解冲突。已合入项根本不渲染这个按钮。
            disabled: !mergeAction.enabled || busy,
            run: () => onMerge(item),
          });
        }
        if (!item.is_main) {
          actions.push({
            key: "delete",
            label: t("sessionWorktree.delete"),
            title: t("sessionWorktree.deleteHint"),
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
                  title={action.title}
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

// 按钮的 title 把「为什么可点/不能点」说在用户点之前；禁用态不能只靠灰掉一片。
function mergeActionHint(
  t: ReturnType<typeof useI18n>["t"],
  action: WorktreeMergeAction,
): string {
  switch (action.reason) {
    case "ready":
      return t("sessionWorktree.mergeHintReady");
    case "conflict":
      return t("sessionWorktree.mergeHintConflict");
    case "merged":
      return t("sessionWorktree.mergeHintMerged");
    case "main":
      return t("sessionWorktree.mergeHintMain");
    case "occupied":
      return t("sessionWorktree.mergeHintOccupied");
    case "noBranch":
      return t("sessionWorktree.mergeHintDetached");
    case "noBinding":
      return t("sessionWorktree.mergeHintNoBinding");
    case "blocked":
      return t("sessionWorktree.mergeHintBlocked");
  }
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
