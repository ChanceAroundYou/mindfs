// 会话「工作区 / worktree」面板。
//
// 一个按钮承载会话的整套目录生命周期：当前 cwd、新建 / 切换 / 关闭 / 合并 worktree，
// 以及任意目录切换（迁移自原 ⋯ 菜单的「修改目录」）。数据与动作在 useSessionWorktree，
// 这里只渲染与点击。
//
// fixed 浮层必须 portal 到 body：主区有 contain: paint，会在面板内部给 fixed 建包含块，
// 不 portal 的浮层会被顶偏一个侧边栏宽度（与 SessionMaintenancePanel 同一原因）。
import React, { useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { useI18n } from "../../i18n/index";
import { PanelShell } from "../shell/PanelShell";
import { WorktreeIcon } from "../task/WorkflowNodeIcons";
import {
  confirmPurgeWorktree,
  mergeWorktreeConflictPrompt,
  sendWorktreePrompt,
} from "./sessionWorktreeActions";
import { CurrentCwd, WorktreeList, Hint, secondaryButtonStyle } from "./SessionWorktreeParts";
import { worktreeHint, worktreeMergeMode } from "./sessionWorktreeView";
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
  /** 后端确认 cwd 真的在活着的 linked worktree 里；标题栏按钮只认这个。 */
  worktreeActive?: boolean;
  /** 冲突时给 agent 发 prompt 需要沿用当前会话的 agent/model/mode。 */
  agent?: string;
  model?: string;
  agentMode?: string;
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
  const [pickAnchor, setPickAnchor] = useState<DOMRect | null>(null);
  const cwdRef = useRef<HTMLDivElement | null>(null);

  const running = control.running || !!state?.running;
  const canRepoint = !!state?.can_repoint && !running;
  const hint = worktreeHint(state, running);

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

  const openPicker = (path: string) => {
    setPickDefault(path || currentDir);
    setPickAnchor(cwdRef.current?.getBoundingClientRect() || null);
    setPickOpen(true);
  };

  const mergeItem = (item: SessionWorktreeItem) => {
    // 有冲突时 mergeable=false，直接 merge 只会拿到 409。改成把 upstream-merge skill
    // 的逐 hunk 收尾规则发给当前会话 agent，由它解完冲突后再走正常的合入流程。
    if (worktreeMergeMode(item) === "conflict") {
      const message = mergeWorktreeConflictPrompt({
        branch: item.branch || "",
        path: item.path,
        target: state?.main_checkout || t("sessionWorktree.mainBranch"),
        promptTemplate: t("sessionWorktree.mergeConflictPrompt"),
      });
      void sendWorktreePrompt({
        rootId: control.rootId,
        sessionKey: control.sessionKey,
        message,
        agent: control.agent,
        model: control.model,
        agentMode: control.agentMode,
        failureMessage: t("sessionWorktree.mergePromptFailed"),
      });
      return;
    }
    void run({ action: "merge", source_path: item.path });
  };

  // 物理删除 = 移除目录 + 强制删除分支 + 清归属元数据。分支可能含未合并提交，
  // 所以除了说明后果的确认框，还要求逐字输入分支名；服务端会再校验同一个确认词。
  const deleteItem = (item: SessionWorktreeItem) => {
    void (async () => {
      const expected = (item.branch || item.path.split(/[\\/]/).filter(Boolean).pop() || "").trim();
      if (!expected) return;
      const ok = await confirmPurgeWorktree({
        expected,
        message: t("sessionWorktree.deleteConfirm", { name: expected }),
        prompt: t("sessionWorktree.deletePrompt", { name: expected }),
      });
      if (!ok) return;
      await run({ action: "delete", target_path: item.path, force: true, confirm: expected });
    })();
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
      floatingScroll
      onClose={onClose}
    >
      <div style={{ display: "flex", flexDirection: "column", gap: "16px", padding: "12px 10px 20px" }}>
        <section style={{ display: "flex", flexDirection: "column", gap: "10px" }}>
          <SectionTitle
            label={t("sessionWorktree.currentCwd")}
            pill={
              hint === "running" ? (
                <BlockedPill>{t("sessionWorktree.runningBlocked")}</BlockedPill>
              ) : undefined
            }
          />
          {state ? (
            <div ref={cwdRef}>
              <CurrentCwd
                dir={currentDir}
                switchHint={t("sessionWorktree.switchHint")}
                disabled={!canRepoint || busy}
                onSegment={(path) => openPicker(path)}
              />
            </div>
          ) : (
            <Hint>{t("sessionWorktree.loading")}</Hint>
          )}

          {hint && hint !== "running" ? (
            <Hint>{hint === "notGit" ? t("sessionWorktree.notGit") : t("sessionWorktree.noBinding")}</Hint>
          ) : null}

        {error ? (
          <div
            role="alert"
            style={{
              borderRadius: "8px",
              border: "1px solid color-mix(in srgb, var(--status-bad) 30%, var(--menu-border))",
              background: "color-mix(in srgb, var(--status-bad) 7%, transparent)",
              color: "var(--status-bad-text)",
              padding: "10px 12px",
              fontSize: "12px",
              display: "flex",
              flexDirection: "column",
              gap: "6px",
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

        </section>

        <section style={{ display: "flex", flexDirection: "column", gap: "10px" }}>
          <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: "8px" }}>
            <SectionTitle label={t("sessionWorktree.worktreesSection")} />
            <button
              type="button"
              aria-label={t("sessionWorktree.create")}
              title={t("sessionWorktree.create")}
              disabled={!canRepoint || busy || (!!state && !state.repo_ok)}
              onClick={() => setCreateOpen((open) => !open)}
              style={plusButtonStyle(!canRepoint || busy || (!!state && !state.repo_ok))}
            >
              +
            </button>
          </div>

        {createOpen ? (
          <div
            style={{
              display: "flex",
              flexDirection: "column",
              gap: "10px",
              padding: "14px 16px",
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
          sessionKey={control.sessionKey}
          onEnter={enter}
          onMerge={mergeItem}
          onDelete={deleteItem}
        />
        </section>
      </div>

      {pickOpen ? (
        <SessionDirectoryPicker
          nodeId={control.nodeId}
          defaultPath={pickDefault}
          anchorRect={pickAnchor}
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
function SectionTitle({ label, pill }: { label: string; pill?: React.ReactNode }) {
  return (
    <div style={{ display: "flex", alignItems: "center", gap: "8px", minWidth: 0 }}>
      <span style={{ fontSize: "13px", fontWeight: 600, color: "var(--text-primary)", letterSpacing: "0.01em" }}>
        {label}
      </span>
      {pill}
    </div>
  );
}

// 「运行中，先停止再切换。」不是普通说明文字：它直接拦住切换动作，放在标题右侧。
function BlockedPill({ children }: { children: React.ReactNode }) {
  return (
    <span
      style={{
        borderRadius: "999px",
        border: "1px solid var(--status-bad)",
        background: "color-mix(in srgb, var(--status-bad) 8%, transparent)",
        color: "var(--status-bad-text)",
        padding: "1px 8px",
        fontSize: "10px",
        lineHeight: "16px",
        whiteSpace: "nowrap",
      }}
    >
      {children}
    </span>
  );
}

// 新增工作树是低频动作：标题右侧一个朴素加号，不占正文一行。
function plusButtonStyle(disabled: boolean): React.CSSProperties {
  return {
    width: "24px",
    height: "24px",
    borderRadius: "6px",
    border: "none",
    background: "transparent",
    color: "var(--text-primary)",
    fontSize: "16px",
    lineHeight: "18px",
    padding: 0,
    cursor: disabled ? "not-allowed" : "pointer",
    opacity: disabled ? 0.5 : 1,
  };
}

function chipStyle(active: boolean): React.CSSProperties {
  return {
    borderRadius: "999px",
    border: `1px solid ${active ? "color-mix(in srgb, var(--accent-color) 45%, var(--menu-border))" : "var(--menu-border)"}`,
    background: active ? "color-mix(in srgb, var(--accent-color) 9%, transparent)" : "transparent",
    color: active ? "var(--accent-color)" : "var(--text-secondary)",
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
    background: "var(--accent-color)",
    color: "#fff",
    padding: "0 14px",
    fontSize: "12px",
    cursor: disabled ? "not-allowed" : "pointer",
    opacity: disabled ? 0.5 : 1,
  };
}
