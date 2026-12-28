import React from "react";
import type { ProjectOption } from "../../layout/ProjectNavigation";
import { ProjectChatBadge } from "../../layout/ProjectChatBadge";
import { useI18n } from "../../i18n";
import { isTaskRequiringAttention } from "../../app/appTask";
import type { WorkspaceProjectGroup } from "../../shared/workspaceBoardTypes";

export function openWorkspaceProjectTarget(group: WorkspaceProjectGroup, onOpen: (rootId: string, nodeId: string) => void): void {
  onOpen(group.rootId, group.nodeId);
}

export function WorkspaceProjectRow({ group, onOpen, selected, onSelect, option }: {
  group: WorkspaceProjectGroup;
  selected?: boolean;
  onSelect?: () => void;
  option?: ProjectOption;
  onOpen: (rootId: string, nodeId: string) => void;
}) {
  const { t } = useI18n();
  const running = group.tasks.filter((item) => item.task.status === "running" && !isTaskRequiringAttention(item.task)).length;
  const summary = t("task.workspaceProjectTaskSummary", { count: group.tasks.length, running });
  return (
    <div style={{ display: "flex", alignItems: "center", gap: 6, padding: "2px 6px", borderRadius: 8,
      background: selected ? "var(--node-row-selected-bg)" : "transparent" }}>
      <button type="button" data-testid="workspace-project-summary" title={group.rootName}
        aria-label={t("task.workspaceSelectProject") + " · " + group.rootName} aria-pressed={selected} onClick={onSelect}
        style={{ flex: 1, minWidth: 0, display: "grid", justifyItems: "start", alignContent: "center",
          gap: 2, minHeight: 44, padding: "4px 0", border: 0, background: "transparent", cursor: "pointer", color: "var(--text-color)" }}>
        <span style={{ maxWidth: "100%", overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap", fontSize: 12, fontWeight: 600 }}>
          {option?.nodeName || group.rootName}
        </span>
        <span title={summary} style={{ maxWidth: "100%", overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap", fontSize: 11, color: "var(--text-secondary)" }}>
          {summary}
        </span>
      </button>
      <ProjectChatBadge rootId={group.rootId} nodeId={group.nodeId} rootDisplayName={option?.name || group.rootName} rootColor={group.color} maxWidth="39%" />
      <button type="button" data-testid="workspace-open-board" title={t("view.board")} aria-label={group.rootName + " · " + t("view.board")}
        onClick={() => openWorkspaceProjectTarget(group, onOpen)}
        style={{ display: "grid", placeItems: "center", border: 0, width: 28, height: 32, background: "transparent", color: "var(--text-secondary)", cursor: "pointer" }}>
        <svg width="15" height="15" viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth="1.5" aria-hidden="true">
          <rect x="2" y="3" width="16" height="14" rx="2"/><path d="M7 3v14M13 3v14"/>
        </svg>
      </button>
    </div>
  );
}
