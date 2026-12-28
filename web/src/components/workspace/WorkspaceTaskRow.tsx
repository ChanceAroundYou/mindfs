import React from "react";
import { useI18n } from "../../i18n";
import { parseTaskSessionErrorMessage, taskStatusLabel } from "../../app/appTask";
import type { WorkspaceTaskItem } from "../../shared/workspaceBoardTypes";

export function WorkspaceTaskRow({ item, projectName, onOpen }: {
  item: WorkspaceTaskItem;
  projectName: string;
  onOpen: (item: WorkspaceTaskItem) => void;
}) {
  const { t } = useI18n();
  const task = item.task;
  const error = parseTaskSessionErrorMessage(task.last_error);
  const label = task.pending_approval ? t("task.pendingApprovalGate")
    : task.pending_asks?.length || task.router_ask ? t("task.workspaceAwaitingAnswer")
    : taskStatusLabel(task.status || "", t);
  return (
    <button
      type="button"
      data-testid="workspace-task-summary"
      onClick={() => onOpen(item)}
      style={{
        width: "100%",
        minWidth: 0,
        display: "flex",
        flexDirection: "column",
        alignItems: "flex-start",
        gap: "3px",
        padding: "8px 10px",
        border: "1px solid var(--border-color)",
        borderRadius: "8px",
        background: "var(--panel-bg)",
        color: "var(--text-primary)",
        textAlign: "left",
        cursor: "pointer",
      }}
    >
      <span style={{ width: "100%", overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap", fontSize: "12px", fontWeight: 700 }}>
        {task.name || task.task_template_name || t("task.unnamed")}
      </span>
      <span style={{ width: "100%", overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap", color: "var(--text-secondary)", fontSize: "10px" }}>
        {projectName} · {label}
        {error && <span title={error} style={{ color: "var(--danger-color, var(--text-secondary))" }}> · {error}</span>}
      </span>
    </button>
  );
}
