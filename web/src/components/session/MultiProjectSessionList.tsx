import { searchLens } from "../common/iconPaths";
import { sessionHeaderButton } from "./sessionListStyles";
import { SessionListRow } from "./SessionListRow";
import React, { useEffect, useState } from "react";
import { useI18n } from "../../i18n/index";
import { unreadCompletedSubscribe } from "../../shared/unreadCompleted";
import { NodeBadgeHeader } from "../account/NodeBadgeHeader";
import { ViewHeader } from "../../layout/ViewHeader";
import { FloatingScroll } from "../common/FloatingScroll";
import { PALETTE } from "../../shared/nodePalette";
import { resolveGroupColor } from "../../shared/sessionGroupDisplay";
import { unreadKey } from "../../shared/unreadCompleted";
import { SESSION_ROW_GAP_PX, TOP_BADGE_LIFT_PX } from "./SessionCardTopBadges";
import {
  ArchiveHeaderButton,
  PinIcon,
} from "./sessionListShared";
import type {
  ProjectSessionGroup,
  ProjectSessionListProps,
  SessionItem,
  VisibleSessionRow,
} from "./sessionListTypes";
import { useMultiProjectSessionList } from "./useMultiProjectSessionList";

export function MultiProjectSessionList({
  groups,
  selectedKey = "",
  selectedRootId = "",
  headerAction,
  loading = false,
  emptyText = "",
  projectSortMode = "name-asc",
  syncingSessionKeys,
  onSearchToggle,
  onSelect,
  onSync,
  onPin,
  onRename,
  onDelete,
  selectedNodeId = "",
  onLoadChildren,
  onArchive,
  onOpenArchivePanel,
  hideHeader = false,
  defaultProjectCollapsed = false,
  projectExpansionResetKey,
}: ProjectSessionListProps) {
  const { t } = useI18n();
  const [unreadKeys, setUnreadKeys] = useState<Set<string>>(() => new Set());
  useEffect(() => unreadCompletedSubscribe(setUnreadKeys), []);
  const effectiveEmptyText = emptyText || t("sessionList.empty");
  const {
    pinnedProjects,
    nodes,
    orderedGroups,
    sessionByKey,
    togglePinnedProject,
    handleProjectHeaderToggle,
    isProjectExpanded,
    groupScopeKey,
    buildRows,
    toggleTaskGroup,
    loadMoreChildren,
    cycleChild,
    loadingChildren,
    childStateKey,
  } = useMultiProjectSessionList({
    groups,
    selectedKey,
    selectedRootId,
    selectedNodeId,
    projectSortMode,
    onLoadChildren,
    defaultProjectCollapsed,
    projectExpansionResetKey,
  });

  return (
    <div style={{ flex: 1, width: "100%", minWidth: 0, minHeight: 0, display: "flex", flexDirection: "column", background: "transparent" }}>
      <ViewHeader
        padding="0 10px 0 2px"
        showToggles={false}
        style={{ display: hideHeader ? "none" : "flex", justifyContent: "space-between" }}
        innerStyle={{ justifyContent: "space-between" }}
      >
        <div style={{ display: "inline-flex", alignItems: "center", gap: "4px" }}>
          {onSearchToggle ? (
            <button
              type="button"
              aria-label={t("sessionList.searchCurrentProject")}
              title={t("sessionList.searchCurrentProject")}
              onClick={onSearchToggle}
              style={sessionHeaderButton}
            >
              <svg xmlns="http://www.w3.org/2000/svg" width="17" height="17" viewBox="0 0 24 24" aria-hidden="true">
                <path fill="currentColor" d={searchLens} />
              </svg>
            </button>
          ) : null}
          <ArchiveHeaderButton onOpen={onOpenArchivePanel} />
        </div>
        {headerAction ? <div style={{ display: "inline-flex", alignItems: "center" }}>{headerAction}</div> : null}
      </ViewHeader>
      {/* G-TT：与单项目侧栏一致，列表滚动条不占宽度且滚动后自动淡出。 */}
      <FloatingScroll style={{ padding: "8px" }}>
        {loading && groups.length === 0 ? (
          <div style={{ fontSize: "12px", color: "var(--text-secondary)", padding: "18px", textAlign: "center" }}>{t("sessionList.loading")}</div>
        ) : groups.length === 0 ? (
          <div style={{ fontSize: "12px", color: "var(--text-secondary)", minHeight: "100%", padding: "12px 18px", display: "flex", alignItems: "center", justifyContent: "center", textAlign: "center", lineHeight: 1.6 }}>
            {effectiveEmptyText}
          </div>
        ) : (
          <div style={{ display: "flex", flexDirection: "column", gap: "9px" }}>
            {orderedGroups.map((group) => {
              const groupNodeId = String((group as any)?._nodeId || "").trim();
              const groupKey = groupScopeKey(group);
              const expanded = isProjectExpanded(group);
              const pinned = !!pinnedProjects[groupKey];
              const projectNodeColor = String((group as any)._nodeColor || resolveGroupColor(group as any, {}, nodes as any) || PALETTE[0]);
              const sessions = expanded ? group.sessions : [];
              const rows = buildRows(sessions, group.rootId, groupNodeId);
              const groupUnreachable = (group as any)._unreachable === true;
              return (
                <section key={groupKey} style={{ minWidth: 0 }}>
                  <div style={{ position: "relative" }}>
                    <NodeBadgeHeader
                      color={projectNodeColor}
                      label={group.rootName || group.rootId}
                      collapsed={!expanded}
                      onClick={() => handleProjectHeaderToggle(group)}
                      notice={groupUnreachable ? t("sessionList.nodeUnreachable") : undefined}
                      completed={!!group.projectRouter?.sessionKey && unreadKeys.has(unreadKey(groupNodeId, group.rootId, group.projectRouter.sessionKey))}
                      projectRouter={group.projectRouter}
                      onOpenProjectRouter={group.projectRouter?.sessionKey ? () => onSelect?.({
                        key: group.projectRouter!.sessionKey,
                        session_key: group.projectRouter!.sessionKey,
                        root_id: group.rootId,
                        _nodeId: groupNodeId,
                        name: "项目主控",
                        type: "chat",
                      }) : undefined}
                    />
                    <button
                      type="button"
                      aria-label={pinned ? t("sessionList.unpinProject") : t("sessionList.pinProject")}
                      title={pinned ? t("sessionList.unpin") : t("sessionList.pin")}
                      onClick={() => togglePinnedProject(group)}
                      style={{
                        position: "absolute",
                        right: 0,
                        top: "50%",
                        transform: "translateY(-50%)",
                        width: "20px",
                        height: "20px",
                        border: "none",
                        borderRadius: "6px",
                        padding: 0,
                        background: "transparent",
                        color: pinned ? projectNodeColor : "var(--text-secondary)",
                        display: "inline-flex",
                        alignItems: "center",
                        justifyContent: "center",
                        cursor: "pointer",
                        opacity: pinned ? 1 : 0.72,
                      }}
                      onMouseEnter={(e) => {
                        e.currentTarget.style.background = "rgba(0,0,0,0.05)";
                        e.currentTarget.style.opacity = "1";
                      }}
                      onMouseLeave={(e) => {
                        e.currentTarget.style.background = "transparent";
                        e.currentTarget.style.opacity = pinned ? "1" : "0.72";
                      }}
                    >
                      <PinIcon pinned={pinned} />
                    </button>
                  </div>
                  {/* 项目名与第一个会话之间的固定间距（用户 2026-10-16）：第一行的徽标排
                      悬在盒顶之上，选中时底色还要再向上拓 TOP_BADGE_LIFT_PX 去包住它 ——
                      这段留白就是给它借位的，所以直接绑同一个常量，改一处两处同步。
                      没徽标、没选中时这段留白照旧在，行距不因状态变化而抖。
                      行距同理绑 SESSION_ROW_GAP_PX：拓位必须落在行间留白里，不能压到
                      上一行（任务分组头悬停底色铺满整行，叠上去就是「相互覆盖」）。 */}
                  <div style={{ display: "flex", flexDirection: "column", gap: SESSION_ROW_GAP_PX, paddingTop: TOP_BADGE_LIFT_PX }}>
                    {rows.map((row) => <SessionListRow
                      key={row.type === "task-group" ? `task-group-${groupNodeId}::${group.rootId}-${row.taskId}` : row.type === "child-toggle" ? `children-toggle-${groupNodeId}::${group.rootId}-${row.parent.key}` : `${groupNodeId}::${row.session.root_id || group.rootId}:${row.session.key}`}
                      row={row} sessionByKey={sessionByKey} unreadKeys={unreadKeys} selectedKey={selectedKey}
                      project={{ rootId: group.rootId, nodeId: String((group as any)._nodeId || ""), nodeColor: String((group as any)._nodeColor || "").trim(), headerColor: projectNodeColor, selectedRootId, selectedNodeId }}
                      syncingSessionKeys={syncingSessionKeys}
                      loadingChild={row.type === "child-toggle" && !!loadingChildren[childStateKey(row.parent, group.rootId, groupNodeId)]}
                      onToggleTask={toggleTaskGroup} onLoadChild={(item) => { void loadMoreChildren(item, group.sessions, group.rootId, groupNodeId); }}
                      onCycleChild={(item) => { if (item.childToggle) void cycleChild(item.session, item.childToggle, group.rootId, groupNodeId); }}
                      onSelect={onSelect} onSync={onSync} onPin={onPin} onRename={onRename} onDelete={onDelete} onArchive={onArchive} />)}
                  </div>
                </section>
              );
            })}
          </div>
        )}
      </FloatingScroll>
      <style>{`
        @keyframes mindfs-bound-pulse {
          0%, 100% { opacity: 1; box-shadow: 0 0 0 1.5px rgba(37,99,235,0.14); }
          50% { opacity: 0.18; box-shadow: 0 0 0 4px rgba(37,99,235,0.08); }
        }
        @keyframes mindfs-hollow-pulse {
          0%, 100% { opacity: 1; }
          50% { opacity: 0.35; }
        }
        @keyframes spin {
          from { transform: rotate(0deg); }
          to { transform: rotate(360deg); }
        }
      `}</style>
    </div>
  );
}
