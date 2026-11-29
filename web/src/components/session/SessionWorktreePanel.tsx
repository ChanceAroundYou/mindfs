// 会话「工作区 / worktree」面板。
//
// 一个按钮承载会话的整套目录生命周期：当前 cwd、新建 / 切换 / 关闭 / 合并 worktree，
// 以及任意目录切换（迁移自原 ⋯ 菜单的「修改目录」）。数据与动作在 useSessionWorktree，
// 这里只渲染与点击。
//
// fixed 浮层必须 portal 到 body：主区有 contain: paint，会在面板内部给 fixed 建包含块，
// 不 portal 的浮层会被顶偏一个侧边栏宽度（与 SessionMaintenancePanel 同一原因）。
import React, { useEffect, useState } from "react";
import { createPortal } from "react-dom";
import { useI18n } from "../../i18n/index";
import { PanelShell } from "../shell/PanelShell";
import { WorktreeIcon } from "../task/WorkflowNodeIcons";
import { confirmDiscardWorktreeChanges } from "./sessionWorktreeActions";
import { SessionDirectoryPicker } from "./SessionDirectoryPicker";
import {
  useSessionWorktree,
  type SessionWorktreeItem,
} from "../../hooks/useSessionWorktree";

export type SessionWorktreeControl = {
  rootId: string;
  sessionKey: string;
  nodeId?: string;
  running: boolean;
  /** 快照里的 work_dir；外部 repoint 后由 WS 推进，面板据此实时跟随。 */
  workDir?: string;
};

export function SessionWorktreePanel({
  control,
  onClose,
}: {
  control: SessionWorktreeControl;
  onClose: () => void;
}) {
  const { t } = useI18n();
  const { state, loading, busy, error, errorFiles, run } = useSessionWorktree({
    rootId: control.rootId,
    sessionKey: control.sessionKey,
    nodeId: control.nodeId,
    enabled: true,
    workDir: control.workDir,
  });

  const [createOpen, setCreateOpen] = useState(false);
  const [branchName, setBranchName] = useState("");
  const [branchMode, setBranchMode] = useState<"new" | "existing">("new");
  const [pickOpen, setPickOpen] = useState(false);
  const [pickDefault, setPickDefault] = useState("");

  const running = control.running || !!state?.running;
  const canRepoint = !!state?.can_repoint && !running;

  useEffect(() => {
    setCreateOpen(false);
    setBranchName("");
    setPickOpen(false);
  }, [control.sessionKey]);

  const currentDir = state?.runtime_root_path || state?.main_checkout || "";

  const doCreate = async () => {
    if (!branchName.trim()) return;
    const ok = await run({ action: "create", branch_mode: branchMode, branch: branchName.trim() });
    if (ok) {
      setCreateOpen(false);
      setBranchName("");
    }
  };

  const enter = (item: SessionWorktreeItem) => {
    if (item.current_cwd || !canRepoint) return;
    void run({ action: "repoint", target_path: item.path });
  };

  const closeItem = (item: SessionWorktreeItem) => {
    void (async () => {
      const force = item.dirty;
      // 有未提交改动才需要二次确认；用应用内弹窗，不用 window.confirm（项目禁用系统弹窗）。
      if (force && !(await confirmDiscardWorktreeChanges(t("sessionWorktree.forceDiscard")))) {
        return;
      }
      await run({ action: "close", target_path: item.path, force });
    })();
  };

  const mergeItem = (item: SessionWorktreeItem) => {
    void run({ action: "merge", source_path: item.path });
  };

  return createPortal(
    <PanelShell
      title={
        <span style={{ display: "inline-flex", alignItems: "center", gap: "8px" }}>
          <WorktreeIcon size={16} />
          {t("sessionWorktree.title")}
        </span>
      }
      width={600}
      showCloseButton
      onClose={onClose}
    >
      <div style={{ display: "flex", flexDirection: "column", gap: "12px" }}>
        <CurrentCwd
          label={t("sessionWorktree.currentCwd")}
          dir={currentDir}
          branch={state?.cwd_branch}
          isWorktree={!!state?.cwd_is_worktree}
          mainLabel={t("sessionWorktree.mainCheckout")}
          worktreeLabel={t("sessionWorktree.worktreeBadge")}
        />

        {running || !canRepoint ? (
          <Hint>
            {running ? t("sessionWorktree.runningBlocked") : t("sessionWorktree.noBinding")}
          </Hint>
        ) : null}
        {state && !state.repo_ok ? <Hint>{t("sessionWorktree.notGit")}</Hint> : null}

        {error ? (
          <div
            role="alert"
            style={{
              borderRadius: "8px",
              border: "1px solid rgba(220, 38, 38, 0.35)",
              background: "rgba(220, 38, 38, 0.08)",
              color: "#dc2626",
              padding: "8px 10px",
              fontSize: "12px",
              display: "flex",
              flexDirection: "column",
              gap: "4px",
            }}
          >
            <span>{error}</span>
            {errorFiles.length > 0 ? (
              <ul style={{ margin: 0, paddingLeft: "16px" }}>
                {errorFiles.map((file) => (
                  <li key={file} style={{ fontFamily: "ui-monospace, monospace", fontSize: "11px" }}>
                    {file}
                  </li>
                ))}
              </ul>
            ) : null}
          </div>
        ) : null}

        <div style={{ display: "flex", gap: "8px", flexWrap: "wrap" }}>
          <button
            type="button"
            disabled={!canRepoint || busy || (!!state && !state.repo_ok)}
            onClick={() => setCreateOpen((open) => !open)}
            style={primaryButtonStyle(!canRepoint || busy || (!!state && !state.repo_ok))}
          >
            {t("sessionWorktree.create")}
          </button>
          <button
            type="button"
            disabled={!canRepoint || busy}
            onClick={() => {
              setPickDefault(currentDir);
              setPickOpen(true);
            }}
            style={secondaryButtonStyle(!canRepoint || busy)}
          >
            {t("sessionWorktree.switchDir")}
          </button>
        </div>

        {createOpen ? (
          <div
            style={{
              display: "flex",
              flexDirection: "column",
              gap: "8px",
              padding: "10px",
              borderRadius: "10px",
              border: "1px solid var(--menu-border)",
              background: "var(--menu-bg)",
            }}
          >
            <label style={{ fontSize: "12px", color: "var(--text-secondary)" }}>
              {t("sessionWorktree.createBranchMode")}
            </label>
            <div style={{ display: "flex", gap: "6px" }}>
              {(["new", "existing"] as const).map((mode) => (
                <button
                  key={mode}
                  type="button"
                  onClick={() => setBranchMode(mode)}
                  style={chipStyle(branchMode === mode)}
                >
                  {mode === "new"
                    ? t("sessionWorktree.branchModeNew")
                    : t("sessionWorktree.branchModeExisting")}
                </button>
              ))}
            </div>
            <input
              value={branchName}
              onChange={(event) => setBranchName(event.target.value)}
              onKeyDown={(event) => {
                if (event.key === "Enter") void doCreate();
              }}
              placeholder={t("sessionWorktree.branchPlaceholder")}
              style={inputStyle}
            />
            <div style={{ display: "flex", justifyContent: "flex-end", gap: "8px" }}>
              <button type="button" onClick={() => setCreateOpen(false)} style={secondaryButtonStyle(false)}>
                {t("sessionWorktree.cancel")}
              </button>
              <button
                type="button"
                disabled={busy || !branchName.trim()}
                onClick={() => void doCreate()}
                style={primaryButtonStyle(busy || !branchName.trim())}
              >
                {t("sessionWorktree.confirmCreate")}
              </button>
            </div>
          </div>
        ) : null}

        <WorktreeList
          items={state?.worktrees || []}
          loading={loading}
          busy={busy}
          canRepoint={canRepoint}
          onEnter={enter}
          onClose={closeItem}
          onMerge={mergeItem}
        />
      </div>

      {pickOpen ? (
        <SessionDirectoryPicker
          nodeId={control.nodeId}
          defaultPath={pickDefault}
          busy={busy}
          error={error}
          onCancel={() => setPickOpen(false)}
          onConfirm={(path) => {
            void run({ action: "repoint", target_path: path }).then((ok) => {
              if (ok) setPickOpen(false);
            });
          }}
        />
      ) : null}
    </PanelShell>,
    document.body,
  );
}

function CurrentCwd({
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
        gap: "4px",
        padding: "10px 12px",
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

function WorktreeList({
  items,
  loading,
  busy,
  canRepoint,
  onEnter,
  onClose,
  onMerge,
}: {
  items: SessionWorktreeItem[];
  loading: boolean;
  busy: boolean;
  canRepoint: boolean;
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
    <div style={{ display: "flex", flexDirection: "column", gap: "8px" }}>
      {worktrees.map((item) => {
        const owners = item.owners || [];
        const others = owners.filter((owner) => !item.current_cwd);
        const canMerge = canRepoint && item.mergeable && !item.owned_by_task && !!item.branch;
        const canClose = canRepoint && !item.owned_by_task;
        return (
          <div
            key={item.path}
            style={{
              borderRadius: "10px",
              border: item.current_cwd ? "1px solid rgba(37, 99, 235, 0.45)" : "1px solid var(--menu-border)",
              background: "var(--menu-bg)",
              padding: "10px 12px",
              display: "flex",
              flexDirection: "column",
              gap: "6px",
            }}
          >
            <div style={{ display: "flex", alignItems: "center", gap: "8px", flexWrap: "wrap" }}>
              <span style={{ fontFamily: "ui-monospace, monospace", fontSize: "12px", color: "var(--text-primary)" }}>
                {item.branch || t("sessionWorktree.detached")}
              </span>
              {item.current_cwd ? <span style={badgeStyle(true)}>{t("sessionWorktree.current")}</span> : null}
              {item.dirty ? <span style={badgeStyle(false, true)}>{t("sessionWorktree.dirty")}</span> : null}
              {item.merged ? <span style={badgeStyle(false)}>{t("sessionWorktree.merged")}</span> : null}
              {owners.length > 0 ? (
                <span style={{ fontSize: "11px", color: "var(--text-secondary)" }}>
                  {t("sessionWorktree.owners")}: {owners.map((owner) => owner.name || owner.session_key).join("、")}
                </span>
              ) : null}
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
            {item.blocked_reason ? (
              <span style={{ fontSize: "11px", color: "#b45309" }}>{item.blocked_reason}</span>
            ) : null}
            <div style={{ display: "flex", gap: "6px", flexWrap: "wrap" }}>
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

function Hint({ children }: { children: React.ReactNode }) {
  return (
    <div style={{ fontSize: "12px", color: "var(--text-secondary)" }}>{children}</div>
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

function chipStyle(active: boolean): React.CSSProperties {
  return {
    borderRadius: "999px",
    border: `1px solid ${active ? "#2563eb" : "var(--menu-border)"}`,
    background: active ? "rgba(37, 99, 235, 0.12)" : "transparent",
    color: active ? "#2563eb" : "var(--text-secondary)",
    padding: "3px 10px",
    fontSize: "12px",
    cursor: "pointer",
  };
}

const inputStyle: React.CSSProperties = {
  height: "32px",
  borderRadius: "8px",
  border: "1px solid var(--menu-border)",
  background: "var(--input-bg, transparent)",
  color: "var(--text-primary)",
  padding: "0 10px",
  fontSize: "12px",
  outline: "none",
};

function primaryButtonStyle(disabled: boolean): React.CSSProperties {
  return {
    height: "30px",
    borderRadius: "8px",
    border: "none",
    background: "#2563eb",
    color: "#fff",
    padding: "0 14px",
    fontSize: "12px",
    cursor: disabled ? "not-allowed" : "pointer",
    opacity: disabled ? 0.5 : 1,
  };
}

function secondaryButtonStyle(disabled: boolean): React.CSSProperties {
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

function dangerButtonStyle(disabled: boolean): React.CSSProperties {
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