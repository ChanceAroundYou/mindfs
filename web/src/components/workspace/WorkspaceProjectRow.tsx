import { BoardIcon } from "../common/ActionIcons";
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
    <div style={{ display: "grid", gridTemplateColumns: "20px minmax(0, 1fr)", alignItems: "center",
      padding: "4px 6px", borderRadius: 8, columnGap: 4 }}>
      <input type="checkbox" data-testid="workspace-project-summary" title={group.rootName} checked={selected} onChange={onSelect}
        aria-label={t("task.workspaceSelectProject") + " · " + group.rootName + " · " + (option?.nodeName || group.nodeId)}
        style={{ gridRow: "span 2", margin: 0, width: 16, height: 16, cursor: "pointer", accentColor: group.color || "auto" }} />
      <div style={{ display: "inline-flex", justifySelf: "start", minWidth: 0, maxWidth: "100%",
        background: "var(--node-badge-bg)", borderRadius: "var(--project-control-radius)" }}>
        <ProjectChatBadge rootId={group.rootId} nodeId={group.nodeId} rootDisplayName={option?.name || group.rootName} rootColor={group.color} wrapName grouped />
        <button type="button" data-testid="workspace-open-board" title={t("view.board")} aria-label={group.rootName + " · " + t("view.board")}
          onClick={() => openWorkspaceProjectTarget(group, onOpen)}
          style={{ display: "grid", placeItems: "center", border: 0, padding: 0, flexShrink: 0,
            width: 24, background: "transparent", color: group.color || "var(--text-secondary)", cursor: "pointer" }}>
          <BoardIcon size={15} />
        </button>
      </div>
      <button type="button" onClick={onSelect} aria-pressed={selected}
        style={{ textAlign: "left", cursor: "pointer", padding: "2px 4px", border: 0, background: "transparent", fontSize: 11, color: "var(--text-secondary)" }}>
        {summary}
      </button>
    </div>
  );
}
