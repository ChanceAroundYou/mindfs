import { BoardIcon } from "../common/ActionIcons";
import React from "react";
import type { ProjectOption } from "../../layout/ProjectNavigation";
import { ProjectChatBadge } from "../../layout/ProjectChatBadge";
import { useI18n } from "../../i18n";
import type { WorkspaceProjectGroup } from "../../shared/workspaceBoardTypes";

export function openWorkspaceProjectTarget(group: WorkspaceProjectGroup, onOpen: (rootId: string, nodeId: string) => void): void {
  onOpen(group.rootId, group.nodeId);
}

export function WorkspaceProjectRow({ group, onOpen, selected, onSelect, onSelectOnly, sessionCount, option }: {
  group: WorkspaceProjectGroup;
  selected: boolean;
  onSelect: () => void;
  onSelectOnly: () => void;
  sessionCount: number;
  option?: ProjectOption;
  onOpen: (rootId: string, nodeId: string) => void;
}) {
  const { t } = useI18n();
  const color = group.color || "var(--accent-color)";
  const summary = t("task.workspaceProjectTaskSummary", { count: group.tasks.length, sessions: sessionCount });
  const hint = t("task.workspaceSelectOnly");
  const hold = React.useRef<{ timer: number; x: number; y: number } | null>(null);
  const suppressClick = React.useRef(false);
  const clearHold = () => {
    if (hold.current) window.clearTimeout(hold.current.timer);
    hold.current = null;
  };
  React.useEffect(() => clearHold, []);

  return (
    <div style={{ position: "relative", display: "grid", gridTemplateColumns: "20px minmax(0, 1fr)",
      alignItems: "center", padding: "4px 0", columnGap: 3 }}>
      <button type="button" data-testid="workspace-project-summary" title={hint} aria-pressed={selected}
        aria-label={[t("task.workspaceSelectProject"), group.rootName, option?.nodeName || group.nodeId, summary].join(" · ")}
        onPointerDown={event => {
          clearHold();
          suppressClick.current = false;
          if (!event.isPrimary || event.button !== 0) return;
          const timer = window.setTimeout(() => {
            hold.current = null;
            suppressClick.current = true;
            onSelectOnly();
          }, 500);
          hold.current = { timer, x: event.clientX, y: event.clientY };
        }}
        onPointerMove={event => {
          const start = hold.current;
          if (start && Math.hypot(event.clientX - start.x, event.clientY - start.y) > 8) {
            suppressClick.current = true;
            clearHold();
          }
        }}
        onPointerUp={clearHold} onPointerCancel={clearHold} onPointerLeave={clearHold}
        onContextMenu={event => event.preventDefault()}
        onClick={event => {
          if (event.detail && suppressClick.current) return;
          if (event.detail >= 2 || event.shiftKey) onSelectOnly();
          else onSelect();
        }}
        style={{ gridRow: "span 2", alignSelf: "stretch", display: "grid", placeItems: "center", padding: 0,
          border: 0, borderRadius: 6, background: "transparent", color, cursor: "pointer", touchAction: "manipulation" }}>
        {/* 整行空白和统计可选，项目名和看板按钮在上层独立导航。 */}
        <span aria-hidden="true" style={{ position: "absolute", inset: 0 }} />
        <span aria-hidden="true" style={{ width: 14, height: 14, boxSizing: "border-box", borderRadius: "50%",
          border: selected ? "2px solid currentColor" : "1px solid var(--text-secondary)", padding: 2,
          background: selected ? "currentColor" : "transparent", backgroundClip: "content-box" }} />
      </button>
      <div style={{ position: "relative", display: "inline-flex", justifySelf: "start", minWidth: 0, maxWidth: "100%" }}>
        <ProjectChatBadge rootId={group.rootId} nodeId={group.nodeId} rootDisplayName={option?.name || group.rootName} rootColor={group.color} wrapName grouped />
        <button type="button" data-testid="workspace-open-board" title={t("view.board")} aria-label={group.rootName + " · " + t("view.board")}
          onClick={() => openWorkspaceProjectTarget(group, onOpen)}
          style={{ display: "grid", placeItems: "center", border: 0, padding: 0, flexShrink: 0,
            width: 24, minHeight: 24, marginBlock: -2, background: "transparent", color, cursor: "pointer" }}>
          <BoardIcon size={19} />
        </button>
      </div>
      <span aria-hidden="true" style={{ pointerEvents: "none", fontSize: 11, lineHeight: 1.4, color: "var(--text-secondary)" }}>
        {summary}
      </span>
    </div>
  );
}
