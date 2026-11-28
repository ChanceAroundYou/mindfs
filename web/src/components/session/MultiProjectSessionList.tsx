import React, { useEffect, useState } from "react";
import { useI18n } from "../../i18n/index";
import { unreadCompletedSubscribe, unreadKeyOfSession } from "../../shared/unreadCompleted";
import { NodeBadgeHeader } from "../account/NodeBadgeHeader";
import { ViewHeader } from "../../layout/ViewHeader";
import { PALETTE } from "../../shared/nodePalette";
import { resolveGroupColor } from "../../shared/sessionGroupDisplay";
import { SessionCardMemo } from "./SessionCard";
import { SESSION_ROW_GAP_PX, TOP_BADGE_LIFT_PX } from "./SessionCardTopBadges";
import {
  ArchiveHeaderButton,
  MAIN_SESSION_ICON_OFFSET,
  MULTI_PROJECT_VISIBLE_LIMIT,
  PinIcon,
  SUB_SESSION_ICON_OFFSET,
  ToggleRowButton,
  isSessionSyncing,
} from "./sessionListShared";
import type {
  ProjectSessionGroup,
  ProjectSessionListProps,
  SessionItem,
  VisibleSessionRow,
} from "./sessionListTypes";
import { TaskSessionGroupHeader } from "./TaskSessionGroupHeader";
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
  onLoadMoreProject,
  onLoadChildren,
  onArchive,
  onOpenArchivePanel,
  hideHeader = false,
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
    loadMoreProject,
    handleProjectHeaderToggle,
    expandedProjects,
    loadingProjects,
    groupDefaultExpanded,
    groupScopeKey,
    buildRows,
    toggleTaskGroup,
    handleChildToggle,
    collapseChild,
    loadingChildren,
    childStateKey,
    topLevelSessionsForGroup,
    topLevelRowCount,
  } = useMultiProjectSessionList({
    groups,
    selectedKey,
    selectedRootId,
    selectedNodeId,
    projectSortMode,
    onLoadMoreProject,
    onLoadChildren,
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
              style={{
                width: "34px",
                height: "34px",
                minWidth: "34px",
                border: "none",
                borderRadius: "8px",
                padding: 0,
                background: "transparent",
                color: "var(--text-secondary)",
                display: "inline-flex",
                alignItems: "center",
                justifyContent: "center",
                cursor: "pointer",
                transition: "all 0.15s ease",
              }}
            >
              <svg xmlns="http://www.w3.org/2000/svg" width="17" height="17" viewBox="0 0 24 24" aria-hidden="true">
                <path fill="currentColor" d="M15.5 14h-.79l-.28-.27A6.47 6.47 0 0 0 16 9.5A6.5 6.5 0 1 0 9.5 16c1.61 0 3.09-.59 4.23-1.57l.27.28v.79l5 4.99L20.49 19zm-6 0C7.01 14 5 11.99 5 9.5S7.01 5 9.5 5S14 7.01 14 9.5S11.99 14 9.5 14" />
              </svg>
            </button>
          ) : null}
          <ArchiveHeaderButton onOpen={onOpenArchivePanel} />
        </div>
        {headerAction ? <div style={{ display: "inline-flex", alignItems: "center" }}>{headerAction}</div> : null}
      </ViewHeader>
      <div style={{ flex: 1, minHeight: 0, overflow: "auto", padding: "8px" }}>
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
              const expanded = expandedProjects[groupKey] ?? groupDefaultExpanded(group);
              const pinned = !!pinnedProjects[groupKey];
              const groupColor = String((group as any)._nodeColor || resolveGroupColor(group as any, {}, nodes as any) || PALETTE[0]);
              const topLevelSessions = topLevelSessionsForGroup(group.sessions);
              const sessions = expanded ? group.sessions : [];
              const rows = buildRows(sessions, group.rootId, groupNodeId);
              const remaining = Math.max(0, group.totalCount - topLevelSessions.length);
              // 预算按行算：任务组只占 1 行（用户 2026-11-20「无论展开还是收起，
              // 把会话组作为一个会话」）。按会话算的话，组里 4 条会话会吃掉 4 份
              // 预算，列表还空着就冒出「还有 N 个会话」。
              const topLevelRows = topLevelRowCount(group.sessions);
              const projectLoading = !!loadingProjects[groupKey];
              const groupUnreachable = (group as any)._unreachable === true;
              return (
                <section key={groupKey} style={{ minWidth: 0 }}>
                  <div style={{ position: "relative" }}>
                    <NodeBadgeHeader
                      color={groupColor}
                      label={group.rootName || group.rootId}
                      collapsed={!expanded}
                      onClick={() => void handleProjectHeaderToggle(group)}
                      notice={groupUnreachable ? t("sessionList.nodeUnreachable") : undefined}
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
                        color: pinned ? groupColor : "var(--text-secondary)",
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
                    {rows.map((row) => {
                      if (row.type === "task-group") {
                        return (
                          <TaskSessionGroupHeader
                            key={`task-group-${groupNodeId}::${group.rootId}-${row.taskId}`}
                            taskId={row.taskId}
                            label={row.label}
                            number={row.number}
                            expanded={row.expanded}
                            onToggle={() => toggleTaskGroup(row.taskId)}
                            // 多项目分组里的会话条目不一定带 root_id（项目号在 group 上），
                            // 而归档/删除的出口用它定位项目库；不补这一层，整组操作会
                            // 落到「当前选中项目」上。和下面会话卡同一个 overlay 口径。
                            members={row.members.map((member) => ({ ...member, root_id: member.root_id || group.rootId }))}
                            onPin={onPin}
                            onArchive={onArchive}
                            onDelete={onDelete}
                          />
                        );
                      }
                      if (row.type === "child-toggle") {
                        const stateKey = childStateKey(row.parent, group.rootId, groupNodeId);
                        const loadingChild = !!loadingChildren[stateKey];
                        return (
                          <ToggleRowButton
                            key={`children-toggle-${groupNodeId}::${group.rootId}-${row.parent.key}`}
                            loading={loadingChild}
                            label={loadingChild ? t("sessionList.loading") : t("sessionList.loadMoreChildren")}
                            showExpandIcon={!loadingChild}
                            marginLeft={SUB_SESSION_ICON_OFFSET}
                            marginBottom="2px"
                            onClick={() => void handleChildToggle(row, group.sessions, group.rootId, groupNodeId)}
                          />
                        );
                      }
                      const session = row.session;
                      const sessionRoot = session.root_id || group.rootId;
                      const groupColor = String((group as any)._nodeColor || "").trim();
                      const childToggle = row.childToggle;
                      return (
                        <SessionCardMemo
                          key={`${String((group as any)._nodeId || "")}::${sessionRoot}:${session.key}`}
                          session={{ ...session, root_id: sessionRoot }}
                          nodeColor={groupColor}
                          sessionByKey={sessionByKey}
                          nested={row.nested}
                          stripNamePrefix={row.stripNamePrefix}
                          selected={session.key === selectedKey && sessionRoot === selectedRootId && String((group as any)._nodeId || "") === String(selectedNodeId || "")}
                          parentHighlighted={false}
                          highlightQuery=""
                          syncing={isSessionSyncing({ ...session, root_id: sessionRoot }, syncingSessionKeys)}
                          childToggle={childToggle}
                          onToggleChildTree={
                            childToggle
                              ? () => {
                                  if (childToggle.expanded) {
                                    collapseChild(session, group.rootId, groupNodeId);
                                    return;
                                  }
                                  void handleChildToggle(
                                    { type: "child-toggle", parent: session, expanded: false },
                                    group.sessions,
                                    group.rootId,
                                    groupNodeId,
                                  );
                                }
                              : undefined
                          }
                          onSelect={onSelect}
                          onSync={onSync}
                          onPin={onPin}
                          onRename={onRename}
                          onDelete={onDelete}
                          onArchive={onArchive}
                          unread={unreadKeys.has(unreadKeyOfSession({ ...session, root_id: sessionRoot, _nodeId: (group as any)?._nodeId }, sessionRoot))}
                        />
                      );
                    })}
                    {expanded && topLevelRows >= MULTI_PROJECT_VISIBLE_LIMIT && remaining > 0 ? (
                      <ToggleRowButton
                        loading={projectLoading}
                        label={projectLoading ? t("sessionList.loading") : t("sessionList.remainingSessions", { count: remaining })}
                        showExpandIcon={!projectLoading}
                        marginLeft={MAIN_SESSION_ICON_OFFSET}
                        onClick={() => void loadMoreProject(group)}
                      />
                    ) : null}
                  </div>
                </section>
              );
            })}
          </div>
        )}
      </div>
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
