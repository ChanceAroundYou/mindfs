// 会话标题栏的「工作区」按钮：WorktreeIcon + 打开 SessionWorktreePanel。
//
// 位置在对话历史（clock）左侧（由 SessionViewerHeader 决定）。图标点亮表示会话 cwd
// 已经钉在某个 worktree 上；小圆点表示运行中（此时新建/切换会被服务端拒绝，按钮仍可开面板看状态）。
import React, { useState } from "react";
import { useI18n } from "../../i18n/index";
import { WorktreeIcon } from "../task/WorkflowNodeIcons";
import { SessionWorktreePanel, type SessionWorktreeControl } from "./SessionWorktreePanel";

export function SessionWorktreeButton({
  control,
  workDir,
}: {
  control: SessionWorktreeControl;
  workDir?: string;
}) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  const active = !!workDir && workDir.trim() !== "";

  return (
    <div style={{ position: "relative", flexShrink: 0 }}>
      <button
        type="button"
        onClick={() => setOpen((value) => !value)}
        aria-label={t("sessionWorktree.button")}
        title={t("sessionWorktree.button")}
        style={{
          width: "28px",
          height: "28px",
          borderRadius: "8px",
          border: "none",
          background: open || active ? "rgba(37, 99, 235, 0.12)" : "transparent",
          color: active ? "#2563eb" : "var(--text-secondary)",
          display: "inline-flex",
          alignItems: "center",
          justifyContent: "center",
          cursor: "pointer",
          outline: "none",
          position: "relative",
        }}
      >
        <WorktreeIcon size={16} />
        {control.running ? (
          <span
            aria-hidden="true"
            style={{
              position: "absolute",
              top: "4px",
              right: "4px",
              width: "6px",
              height: "6px",
              borderRadius: "999px",
              background: "var(--accent-color, #2563eb)",
            }}
          />
        ) : null}
      </button>
      {open ? <SessionWorktreePanel control={control} onClose={() => setOpen(false)} /> : null}
    </div>
  );
}