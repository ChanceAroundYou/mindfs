// 会话标题栏的「工作区」按钮：WorktreeIcon + 打开 SessionWorktreePanel。
//
// 只有后端确认 cwd 真的在 linked worktree 里时，才在图标右上角显示一个主题色小圆点；
// 其它情况（普通主 checkout、仅 work_dir 非空、会话运行中）都不再点亮按钮。
import React, { useState } from "react";
import { useI18n } from "../../i18n/index";
import { WorktreeIcon } from "../common/WorktreeIcon";
import { SessionWorktreePanel, type SessionWorktreeControl } from "./SessionWorktreePanel";

export function SessionWorktreeButton({
  control,
}: {
  control: SessionWorktreeControl;
}) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  const inWorktree = !!control.worktreeActive;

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
          background: open ? "var(--selection-bg)" : "transparent",
          color: inWorktree ? "var(--ink-teal)" : "var(--text-secondary)",
          display: "inline-flex",
          alignItems: "center",
          justifyContent: "center",
          cursor: "pointer",
          outline: "none",
          position: "relative",
        }}
      >
        <WorktreeIcon size={16} />
        {inWorktree ? (
          <span
            aria-hidden="true"
            style={{
              position: "absolute",
              top: "4px",
              right: "4px",
              width: "6px",
              height: "6px",
              borderRadius: "999px",
              background: "var(--accent-color)",
            }}
          />
        ) : null}
      </button>
      {open ? <SessionWorktreePanel control={control} onClose={() => setOpen(false)} /> : null}
    </div>
  );
}