import React from "react";
import { useI18n } from "../../i18n";
import { isTaskRequiringAttention } from "../../app/appTask";
import type { WorkspaceProjectGroup } from "../../shared/workspaceBoardTypes";

export function openWorkspaceProjectTarget(group: WorkspaceProjectGroup, onOpen: (rootId: string, nodeId: string) => void): void {
  onOpen(group.rootId, group.nodeId);
}

export function WorkspaceProjectRow({ group, onOpen }: {
  group: WorkspaceProjectGroup;
  onOpen: (rootId: string, nodeId: string) => void;
}) {
  const { t } = useI18n();
  const running = group.tasks.filter((item) => item.task.status === "running" && !isTaskRequiringAttention(item.task)).length;
  return (
    <button
      type="button"
      data-testid="workspace-project-summary"
      title={group.rootName}
      onClick={() => openWorkspaceProjectTarget(group, onOpen)}
      style={{
        width: "100%",
        minHeight: "42px",
        display: "flex",
        alignItems: "center",
        gap: "8px",
        padding: "8px 10px",
        border: "1px solid var(--border-color)",
        borderRadius: "8px",
        background: "transparent",
        color: group.color || "var(--text-primary)",
        textAlign: "left",
        cursor: "pointer",
      }}
    >
      <span style={{ flex: 1, minWidth: 0, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap", fontSize: "12px", fontWeight: 700 }}>
        {group.rootName}
      </span>
      <span style={{ flexShrink: 0, color: "var(--text-secondary)", fontSize: "10px" }}>
        {t("task.workspaceProjectTaskSummary", { count: group.tasks.length, running })}
      </span>
    </button>
  );
}
