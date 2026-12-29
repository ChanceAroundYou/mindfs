import React, { useMemo } from "react";
import { useI18n } from "../../i18n";
import { unreadKeyOfSession } from "../../shared/unreadCompleted";
import { SessionCardMemo } from "./SessionCard";
import { SUB_SESSION_ICON_OFFSET, ToggleRowButton, isSessionSyncing } from "./sessionListShared";
import { TaskSessionGroupHeader } from "./TaskSessionGroupHeader";
import type { SessionItem, SessionListProps, VisibleSessionRow } from "./sessionListTypes";

type Props = Pick<SessionListProps, "onSelect" | "onSync" | "onPin" | "onRename" | "onDelete" | "onArchive" | "syncingSessionKeys"> & {
  row: VisibleSessionRow;
  sessionByKey: Map<string, SessionItem>;
  unreadKeys: Set<string>;
  selectedKey: string;
  selectedParentKey?: string;
  highlightQuery?: string;
  activityNodeId?: string;
  activityRootId?: string;
  project?: { rootId: string; nodeId: string; nodeColor: string; headerColor: string; selectedRootId: string; selectedNodeId: string };
  loadingChild: boolean;
  onToggleTask: (taskId: string) => void;
  onLoadChild: (row: Extract<VisibleSessionRow, { type: "child-toggle" }>) => void;
  onCycleChild: (row: Extract<VisibleSessionRow, { type: "session" }>) => void;
};

export function SessionListRow({ row, sessionByKey, unreadKeys, selectedKey, selectedParentKey, highlightQuery = "", activityNodeId, activityRootId, project, loadingChild, onToggleTask, onLoadChild, onCycleChild, syncingSessionKeys, onSelect, onSync, onPin, onRename, onDelete, onArchive }: Props) {
  const { t } = useI18n();
  const source = row.type === "session" ? row.session : undefined;
  const rootId = source?.root_id || project?.rootId;
  const session = useMemo(() => source && project && !source.root_id ? { ...source, root_id: rootId } : source, [source, project?.rootId, rootId]);
  const members = row.type === "task-group" ? row.members : undefined;
  const scopedMembers = useMemo(() => project && members ? members.map(member => member.root_id ? member : { ...member, root_id: project.rootId }) : members, [members, project?.rootId]);
  if (row.type === "task-group") return <TaskSessionGroupHeader taskId={row.taskId} label={row.label} number={row.number} expanded={row.expanded} onToggle={() => onToggleTask(row.taskId)} nodeColor={project?.headerColor} members={scopedMembers!} onPin={onPin} onArchive={onArchive} onDelete={onDelete} />;
  if (row.type === "child-toggle") return <ToggleRowButton loading={loadingChild} label={loadingChild ? t("sessionList.loading") : t("sessionList.loadMoreChildren")} showExpandIcon={false} marginLeft={SUB_SESSION_ICON_OFFSET} marginBottom="2px" onClick={() => onLoadChild(row)} />;
  if (!session) return null;
  const selected = session.key === selectedKey && (!project || (rootId === project.selectedRootId && project.nodeId === project.selectedNodeId));
  const unreadSession = project ? { ...session, _nodeId: project.nodeId } : session;
  return <SessionCardMemo session={session} activityNodeId={project?.nodeId || activityNodeId} activityRootId={project?.rootId || activityRootId} nodeColor={project?.nodeColor} sessionByKey={sessionByKey} nested={row.nested} stripNamePrefix={row.stripNamePrefix} selected={selected} parentHighlighted={row.parentHighlighted || (!!selectedParentKey && session.key === selectedParentKey)} highlightQuery={highlightQuery} syncing={isSessionSyncing(session, syncingSessionKeys)} childToggle={row.childToggle} onToggleChildTree={row.childToggle ? () => onCycleChild(row) : undefined} onSelect={onSelect} onSync={onSync} onPin={onPin} onRename={onRename} onDelete={onDelete} onArchive={onArchive} unread={unreadKeys.has(unreadKeyOfSession(unreadSession, rootId))} />;
}
