import { searchLens } from "../common/iconPaths";
import { olderSessionsStyle, sessionHeaderButton } from "./sessionListStyles";
import { SessionListRow } from "./SessionListRow";
import React, { useEffect, useMemo, useRef, useState } from "react";
import { ViewHeader } from "../../layout/ViewHeader";
import { FloatingScroll } from "../common/FloatingScroll";
import { useI18n } from "../../i18n/index";
import { unreadCompletedSubscribe } from "../../shared/unreadCompleted";
import { SESSION_ROW_GAP_PX, TOP_BADGE_LIFT_PX } from "./SessionCardTopBadges";
import { ChevronLeftIcon, iconButtonStyle } from "./sessionCardHelpers";
import {
  ArchiveHeaderButton,
  MAIN_SESSION_ICON_OFFSET,
  forkSessionDisplayName,
} from "./sessionListShared";
import type { SessionItem, SessionListProps, VisibleSessionRow } from "./sessionListTypes";
import { useSessionChildTree } from "./useSessionChildTree";

export type {
  SessionType,
  SessionItem,
  SessionListProps,
  ProjectSessionGroup,
  ProjectSessionListProps,
} from "./sessionListTypes";
export { MultiProjectSessionList } from "./MultiProjectSessionList";

export function SessionList({
  sessions,
  activityNodeId,
  activityRootId,
  selectedKey = "",
  headerAction,
  searchOpen = false,
  searchResultsMode = false,
  searchQuery = "",
  searchLoading = false,
  emptyText = "",
  onSearchToggle,
  onSearchBack,
  onSearchQueryChange,
  onSearchSubmit,
  onSearchBlur,
  syncingSessionKeys,
  onSelect,
  onSync,
  onPin,
  onRename,
  onDelete,
  onLoadChildren,
  onLoadOlder,
  loadingOlder = false,
  hasMore = false,
  onArchive,
  onOpenArchivePanel,
}: SessionListProps) {
  const { t } = useI18n();
  const [unreadKeys, setUnreadKeys] = useState<Set<string>>(() => new Set());
  useEffect(() => unreadCompletedSubscribe(setUnreadKeys), []);
  const effectiveEmptyText = emptyText || t("sessionList.empty");
  const searchInputRef = useRef<HTMLInputElement | null>(null);
  const searchBlurTimerRef = useRef<number | null>(null);
  const childTree = useSessionChildTree({
    sessions,
    selectedKey,
    stateKey: (session) => session.key,
    onLoadChildren,
  });
  const { loadingChildren } = childTree;
  const visibleSessions = searchResultsMode
    ? sessions.map((session): VisibleSessionRow => ({ type: "session", session }))
    : childTree.buildRows(sessions);
  const selectedParentKey = useMemo(() => {
    if (!selectedKey) return "";
    return sessions.find((item) => item.key === selectedKey)?.parent_session_key || "";
  }, [selectedKey, sessions]);
  const sessionByKey = useMemo(() => {
    const byKey = new Map<string, SessionItem>();
    for (const item of sessions) {
      byKey.set(item.key, item);
    }
    return byKey;
  }, [sessions]);

  useEffect(() => {
    if (!searchOpen) return;
    searchInputRef.current?.focus();
    searchInputRef.current?.select();
  }, [searchOpen]);

  useEffect(() => {
    return () => {
      if (searchBlurTimerRef.current) {
        window.clearTimeout(searchBlurTimerRef.current);
      }
    };
  }, []);

  // 文本行只翻页；卡片上的图标统一走共享 hook 的三态循环。
  const handleChildLoadMore = (row: Extract<VisibleSessionRow, { type: "child-toggle" }>) =>
    childTree.loadMoreChildren(row, sessions);

  return (
    <div
      style={{
        flex: 1,
        width: "100%",
        minWidth: 0,
        minHeight: 0,
        display: "flex",
        flexDirection: "column",
        background: "transparent",
      }}
    >
      {/* 统一的 Header 边栏 */}
      <ViewHeader
        padding={searchResultsMode ? "0 10px 0 4px" : "0 10px 0 2px"}
        showToggles={false}
        style={{ justifyContent: "space-between" }}
        innerStyle={{ justifyContent: "space-between" }}
      >
        {searchResultsMode ? (
          <button
            type="button"
            onClick={onSearchBack}
            aria-label={t("sessionList.back")}
            style={iconButtonStyle(false)}
          >
            <ChevronLeftIcon />
          </button>
        ) : (
          <div style={{ display: "inline-flex", alignItems: "center", gap: "4px" }}>
            {onSearchToggle ? (
              <button
                type="button"
                aria-label={searchOpen ? t("sessionList.closeSearch") : t("sessionList.search")}
                title={searchOpen ? t("sessionList.closeSearch") : t("sessionList.search")}
                onClick={onSearchToggle}
                style={searchOpen ? { ...sessionHeaderButton, color: "var(--accent-color)" } : sessionHeaderButton}
              >
                <svg xmlns="http://www.w3.org/2000/svg" width="17" height="17" viewBox="0 0 24 24" aria-hidden="true">
                  <path fill="currentColor" d={searchLens} />
                </svg>
              </button>
            ) : null}
            <ArchiveHeaderButton onOpen={onOpenArchivePanel} />
          </div>
        )}
        {headerAction ? (
          <div style={{ display: "inline-flex", alignItems: "center" }}>
            {headerAction}
          </div>
        ) : null}
      </ViewHeader>

      {searchOpen ? (
        <div
          style={{
            padding: "10px 12px",
            borderBottom: "1px solid var(--border-color)",
            flexShrink: 0,
            background: "var(--mindfs-topbar-bg, transparent)",
          }}
        >
          <div
          style={{
            display: "flex",
            alignItems: "center",
            gap: "8px",
            border: "1px solid rgba(148,163,184,0.22)",
            borderRadius: "10px",
            padding: "0 10px",
            height: "34px",
            background: "transparent",
          }}
        >
            {searchLoading ? (
              <span
                aria-label={t("sessionList.searching")}
                style={{
                  width: "14px",
                  height: "14px",
                  borderRadius: "50%",
                  border: "1.5px solid rgba(100,116,139,0.45)",
                  borderTopColor: "var(--accent-color)",
                  display: "inline-block",
                  flexShrink: 0,
                  animation: "spin 0.8s linear infinite",
                }}
              />
            ) : (
              <svg xmlns="http://www.w3.org/2000/svg" width="14" height="14" viewBox="0 0 24 24" aria-hidden="true" style={{ color: "var(--text-secondary)", flexShrink: 0 }}>
                <path fill="currentColor" d={searchLens} />
              </svg>
            )}
            <input
              ref={searchInputRef}
              type="text"
              value={searchQuery}
              placeholder={t("sessionList.searchPlaceholder")}
              onChange={(e) => onSearchQueryChange?.(e.target.value)}
              onBlur={() => {
                if (searchResultsMode) {
                  return;
                }
                if (searchBlurTimerRef.current) {
                  window.clearTimeout(searchBlurTimerRef.current);
                }
                searchBlurTimerRef.current = window.setTimeout(() => {
                  onSearchBlur?.();
                }, 120);
              }}
              onKeyDown={(e) => {
                if (e.key === "Enter") {
                  e.preventDefault();
                  onSearchSubmit?.();
                }
              }}
              style={{
                flex: 1,
                minWidth: 0,
                border: "none",
                outline: "none",
                background: "transparent",
                color: "var(--text-primary)",
                fontSize: "13px",
              }}
            />
            {searchQuery ? (
              <button
                type="button"
                onClick={() => onSearchQueryChange?.("")}
                onMouseDown={(e) => e.preventDefault()}
                aria-label={t("sessionList.clearSearch")}
                style={{
                  width: "18px",
                  height: "18px",
                  border: "none",
                  borderRadius: "999px",
                  padding: 0,
                  background: "rgba(148,163,184,0.18)",
                  color: "var(--text-secondary)",
                  display: "inline-flex",
                  alignItems: "center",
                  justifyContent: "center",
                  cursor: "pointer",
                  flexShrink: 0,
                }}
              >
                <svg width="10" height="10" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                  <line x1="18" y1="6" x2="6" y2="18" />
                  <line x1="6" y1="6" x2="18" y2="18" />
                </svg>
              </button>
            ) : null}
          </div>
        </div>
      ) : null}

      {/* G-TT：会话列表滚动容器用 FloatingScroll —— 原生滚动条不占宽度，
          浮动拇指在滚动/悬停时出现，停下后自动淡出。
          顶部留白 ≥ 徽标拓位高度：第一行选中时底色要向上拓 TOP_BADGE_LIFT_PX 包住徽标，
          留 8px 会把它削掉 1px（滚动容器按 padding box 裁剪）。 */}
      <FloatingScroll style={{ padding: `${TOP_BADGE_LIFT_PX}px 8px 8px` }}>
        {!sessions.length ? (
          emptyText ? (
            <div
              style={{
                fontSize: "12px",
                color: "var(--text-secondary)",
                minHeight: "100%",
                padding: "12px 18px",
                display: "flex",
                alignItems: "center",
                justifyContent: "center",
                textAlign: "center",
                lineHeight: 1.6,
              }}
            >
              {effectiveEmptyText}
            </div>
          ) : null
        ) : (
          // 行距不是审美值：它是下一行选中底色拓位的落点（见 SESSION_ROW_GAP_PX）。
          // 压回 2px 就会让拓位压进上一行的盒子，任务分组头悬停时出现「相互覆盖」。
          <div style={{ display: "flex", flexDirection: "column", gap: SESSION_ROW_GAP_PX }}>
            {visibleSessions.map((row) => <SessionListRow
              key={row.type === "task-group" ? `task-group-${row.taskId}` : row.type === "child-toggle" ? `children-toggle-${row.parent.key}` : `${String((row.session as any)._nodeId || "")}::${row.session.key}`}
              activityNodeId={activityNodeId} activityRootId={activityRootId}
              row={row} sessionByKey={sessionByKey} unreadKeys={unreadKeys} selectedKey={selectedKey} selectedParentKey={selectedParentKey}
              highlightQuery={searchResultsMode ? searchQuery : ""} syncingSessionKeys={syncingSessionKeys}
              loadingChild={row.type === "child-toggle" && !!loadingChildren[row.parent.key]}
              onToggleTask={childTree.toggleTaskGroup} onLoadChild={handleChildLoadMore}
              onCycleChild={(item) => { if (item.childToggle) void childTree.cycleChild(item.session, item.childToggle); }}
              onSelect={onSelect} onSync={onSync} onPin={onPin} onRename={onRename} onDelete={onDelete} onArchive={onArchive} />)}
            {hasMore ? (
              <button
                type="button"
                onClick={onLoadOlder}
                disabled={loadingOlder}
                style={olderSessionsStyle(loadingOlder)}
              >
                {loadingOlder ? t("sessionList.loading") : t("sessionList.loadMore")}
              </button>
            ) : null}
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
