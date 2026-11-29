import React, { memo } from "react";
import { useI18n } from "../../i18n/index";
import {
  formatTime,
  renderHighlightedText,
  iconButtonStyle,
  ChevronLeftIcon,
  inlineActionStyle,
} from "./sessionCardHelpers";
import {
  RECENT_CHILD_LIMIT,
  type ChildTreeToggleState,
} from "./sessionChildTreeMode";
import type { SessionItem } from "./sessionListTypes";

import { useSessionCard } from "./useSessionCard";
import { taskSessionMemberLabel } from "./sessionTaskGroups";
import { SessionCardIcon } from "./SessionCardIcon";
import { SessionCardOverflowMenu } from "./SessionCardOverflowMenu";
import { ChildTreeChevronIcon } from "./sessionListShared";
import {
  SessionCardTopBadges,
  TOP_BADGE_LIFT_PX,
  hasSessionTopBadges,
} from "./SessionCardTopBadges";

function childTreeModeLabel(toggle: ChildTreeToggleState, t: ReturnType<typeof useI18n>["t"]): string {
  if (toggle.mode === 1) {
    // 单下箭头这一档在子会话不超过 3 条且没有下一页时已经是「全部」，
    // 文案不能再说「最新 3 个」，否则用户会以为还有没展开的内容。
    return toggle.childCount > RECENT_CHILD_LIMIT || toggle.hasMore
      ? t("sessionList.childTreeRecent")
      : t("sessionList.childTreeAll");
  }
  if (toggle.mode === 2) return t("sessionList.childTreeAll");
  return t("sessionList.childTreeCollapsed");
}

function SessionCard({
  session,
  sessionByKey,
  selected,
  nodeColor,
  parentHighlighted,
  highlightQuery,
  syncing = false,
  unread = false,
  nested = false,
  stripNamePrefix = "",
  onSelect,
  onSync,
  onPin,
  onRename,
  onDelete,
  onArchive,
  childToggle,
  onToggleChildTree,
}: {
  session: SessionItem;
  sessionByKey: Map<string, SessionItem>;
  selected: boolean;
  nodeColor?: string;
  parentHighlighted?: boolean;
  highlightQuery?: string;
  syncing?: boolean;
  unread?: boolean;
  // nested：被收进任务分组，只借子会话的缩进。语义上它仍是顶层会话，
  // 所以 isSubagent 不动 —— 顶部徽标、右键菜单、跳转行为都保持原样。
  nested?: boolean;
  // stripNamePrefix：被收进任务分组时，名字里与分组头重复的共享前缀
  // （`任务名 · ` / `任务名 / `）。只影响展示，不落库、不改重命名草稿。
  stripNamePrefix?: string;
  onSelect?: (session: SessionItem) => void;
  onSync?: (session: SessionItem) => Promise<void> | void;
  onPin?: (session: SessionItem, pinned: boolean) => Promise<boolean> | boolean;
  onRename?: (session: SessionItem, nextName: string) => Promise<boolean> | boolean;
  onDelete?: (session: SessionItem) => void;
  onArchive?: (session: SessionItem, archived: boolean) => Promise<boolean> | boolean;
  // childToggle：仅当这条会话被选中且带子会话时由 buildRows 给出，
  // 卡片在灯/时间左侧渲染三态收展图标；未选中时字段缺席，按钮整个不渲染。
  childToggle?: ChildTreeToggleState & { loading: boolean };
  onToggleChildTree?: () => void;
}) {
  const card = useSessionCard({ session, sessionByKey, selected, nodeColor, parentHighlighted, syncing, onRename });
  const {
    t,
    locale,
    isClosed,
    isPinned,
    isArchived,
    isSubagent,
    storedName,
    displayName,
    snippet,
    isSearchResult,
    menuOpen,
    setMenuOpen,
    editing,
    setEditing,
    draftName,
    setDraftName,
    saving,
    effectiveNodeColor,
    rowBackground,
    hovered,
    setHovered,
    menuRef,
    inputRef,
    composingRef,
    cancelEditing,
    submitRename,
    hexToRgbaApp,
  } = card;

  // 选中底色要不要向上拓展去包住名字上方那排徽标（用户 2026-10-16）。
  // 徽标全隐藏时 0 —— 那种行不多占上一个会话的留白。编辑态下名字上方那排不渲染，
  // 也就不该拓出一块盖着空气的深色底。
  const liftTop = (selected || hovered) && !editing && hasSessionTopBadges(session, isSubagent, unread) ? TOP_BADGE_LIFT_PX : 0;

  // 分组内的会话不再重复分组头的任务名（2026-11-20 用户决策）；改过名的会话
  // 不以任务基名开头，taskSessionMemberLabel 会原样返回。
  const shownName = stripNamePrefix ? taskSessionMemberLabel(displayName, stripNamePrefix) : displayName;

  return (
    <div
      style={{
        width: "100%",
        display: "flex",
        alignItems: "center",
        gap: 0,
        padding: "2px 0",
        borderRadius: "8px",
        position: "relative",
        // G-SP：选中/悬停底铺满整行（含时间列与三点菜单），和任务组整行高亮一致。
        background: rowBackground,
        transition: "background 0.15s ease",
        // 子代理的折角回到名字前：保留原有 10px 子层级缩进，和普通会话图标位一起布局。
        // 子代理与任务分组内的会话共用同一级缩进：前者本来就是子层级，后者是
        // 分组头的从属行（2026-11-20 方案 A）。
        paddingLeft: isSubagent || nested ? "10px" : 0,
      }}
    >
      <div
        data-session-top-lift={liftTop ? "" : undefined}
        style={{
          textAlign: "left" as const,
          // 借位就是这一张盒本身：负外边距把盒顶提上去，等量补进上内边距让名字留在原位，
          // 外边距盒总高不变 —— 行高、行距、后面的会话都不动。
          // 底色已交给整行（见外层 rowBackground），这里只留边框与布局。
          // 代价是提起的这段盒会伸进上一行：行距必须 ≥ 提多少（见 SESSION_ROW_GAP_PX，
          // 由上面那排徽标的高度反推出来），否则两层半透明边框叠在一起就是 2026-11-28 那次
          // 「会话列表相互覆盖」。
          marginTop: liftTop ? `-${liftTop}px` : 0,
          padding: editing ? "7px 0 7px 2px" : `${7 + liftTop}px 4px 7px 2px`,
          borderRadius: "8px",
          border: "1px solid transparent",
          flex: 1,
          minWidth: 0,
          display: "flex",
          alignItems: "center",
          gap: isSubagent || nested ? "3px" : "6px",
          transition: "all 0.15s ease",
          position: "relative",
        }}
      >
        <SessionCardIcon
          session={session}
          isSubagent={isSubagent}
          isSearchResult={isSearchResult}
          nodeColor={effectiveNodeColor || undefined}
        />

        {editing ? (
          <input
            ref={inputRef}
            value={draftName}
            disabled={saving}
            onChange={(e) => {
              setDraftName(e.target.value);
              e.currentTarget.scrollLeft = e.currentTarget.scrollWidth;
            }}
            onClick={(e) => e.stopPropagation()}
            onCompositionStart={() => {
              composingRef.current = true;
            }}
            onCompositionEnd={() => {
              composingRef.current = false;
            }}
            onKeyDown={(e) => {
              e.stopPropagation();
              if (e.key === "Escape") {
                e.preventDefault();
                cancelEditing();
                return;
              }
              if (e.key !== "Enter") {
                return;
              }
              const nativeEvent = e.nativeEvent as KeyboardEvent;
              const isComposing =
                composingRef.current ||
                nativeEvent.isComposing ||
                nativeEvent.keyCode === 229;
              if (isComposing) {
                return;
              }
              e.preventDefault();
              void submitRename();
            }}
            style={{
              minWidth: 0,
              flex: 1,
              height: "28px",
              borderRadius: "6px",
              border: "1px solid var(--accent-color)",
              background: "var(--content-bg, #fff)",
              color: "var(--text-primary)",
              fontSize: "13px",
              fontWeight: 600,
              padding: "0 10px 0 8px",
              outline: "none",
              boxSizing: "border-box",
            }}
          />
        ) : (
          <button
            type="button"
            onClick={() => onSelect?.(session)}
            style={{
              minWidth: 0,
              flex: 1,
              border: "none",
              background: "transparent",
              padding: 0,
              cursor: "pointer",
              textAlign: "left",
              // 绿 worktree 标签的定位基准（G-AD）：left:0 / bottom:100% = 名字左上方。
              position: "relative",
              color: selected ? (effectiveNodeColor || "var(--accent-color)") : "var(--text-primary)",
            }}
            onMouseEnter={() => {
              if (!selected && !parentHighlighted) setHovered(true);
            }}
            onMouseLeave={() => {
              if (!selected && !parentHighlighted) setHovered(false);
            }}
          >
            <SessionCardTopBadges
              session={session}
              isSubagent={isSubagent}
              nodeColor={effectiveNodeColor || undefined}
              unread={unread}
            />
            <span
              // 名字单行截断：侧栏窄，长名字（任务名 · 节点名 · 触发留言）会被
              // 截掉后半段，而区分同一任务不同轮次的正是后半段。title 让鼠标
              // 悬停能看到全名，不用改行高。
              title={shownName}
              style={{
                display: "block",
                fontSize: "13px",
                fontWeight: selected ? 600 : 500,
                whiteSpace: "nowrap",
                overflow: "hidden",
                textOverflow: "ellipsis",
              }}
            >
              {renderHighlightedText(shownName, highlightQuery, {
                color: selected ? (effectiveNodeColor || "var(--accent-color)") : "var(--text-primary)",
              })}
            </span>
            {snippet ? (
              <span
                style={{
                  marginTop: "2px",
                  display: "block",
                  fontSize: "11px",
                  lineHeight: 1.45,
                  color: "var(--text-secondary)",
                  whiteSpace: "nowrap",
                  overflow: "hidden",
                  textOverflow: "ellipsis",
                }}
              >
                {renderHighlightedText(snippet, highlightQuery, {
                  color: "var(--text-secondary)",
                })}
              </span>
            ) : null}
          </button>
        )}

        {editing ? (
          <div
            style={{
              flexShrink: 0,
              display: "inline-flex",
              alignItems: "center",
              gap: 0,
            }}
          >
            <button
              type="button"
              onMouseDown={(e) => e.preventDefault()}
              onClick={(e) => {
                e.stopPropagation();
                void submitRename();
              }}
              disabled={saving}
              aria-label={t("sessionList.confirmRename")}
              style={{
                ...inlineActionStyle,
                width: "18px",
                color: "var(--accent-color)",
                opacity: saving ? 0.6 : 1,
                cursor: saving ? "default" : "pointer",
              }}
            >
              <svg
                width="13"
                height="13"
                viewBox="0 0 24 24"
                fill="none"
                stroke="currentColor"
                strokeWidth="2.5"
                strokeLinecap="round"
                strokeLinejoin="round"
                aria-hidden="true"
              >
                <polyline points="20 6 9 17 4 12" />
              </svg>
            </button>
            <button
              type="button"
              onMouseDown={(e) => e.preventDefault()}
              onClick={(e) => {
                e.stopPropagation();
                cancelEditing();
              }}
              disabled={saving}
              aria-label={t("sessionList.cancelRename")}
              style={{
                ...inlineActionStyle,
                width: "18px",
                opacity: saving ? 0.6 : 1,
                cursor: saving ? "default" : "pointer",
              }}
            >
              <svg
                width="12"
                height="12"
                viewBox="0 0 24 24"
                fill="none"
                stroke="currentColor"
                strokeWidth="2"
                strokeLinecap="round"
                strokeLinejoin="round"
                aria-hidden="true"
              >
                <line x1="18" y1="6" x2="6" y2="18" />
                <line x1="6" y1="6" x2="18" y2="18" />
              </svg>
            </button>
          </div>
        ) : null}

      </div>

      {childToggle && onToggleChildTree ? (
        <button
          type="button"
          aria-label={childTreeModeLabel(childToggle, t)}
          title={childTreeModeLabel(childToggle, t)}
          disabled={childToggle.loading}
          onClick={(event) => {
            event.stopPropagation();
            onToggleChildTree();
          }}
          style={{
            flexShrink: 0,
            width: "20px",
            height: "24px",
            marginLeft: "2px",
            border: "none",
            borderRadius: "6px",
            padding: 0,
            background: "transparent",
            color: "var(--text-secondary)",
            display: "inline-flex",
            alignItems: "center",
            justifyContent: "center",
            cursor: childToggle.loading ? "default" : "pointer",
            opacity: childToggle.loading ? 0.45 : 0.85,
          }}
        >
          <ChildTreeChevronIcon mode={childToggle.mode} />
        </button>
      ) : null}

      {!editing ? (
        <div
          style={{
            flexShrink: 0,
            minWidth: "24px",
            display: "flex",
            alignItems: "center",
            justifyContent: "flex-end",
            paddingLeft: "2px",
          }}
        >
          {syncing ? (
            <span
              aria-label={t("sessionList.syncing")}
              title={t("sessionList.syncing")}
              style={{
                width: "12px",
                height: "12px",
                borderRadius: "50%",
                border: "1.5px solid rgba(100,116,139,0.35)",
                borderTopColor: "var(--accent-color)",
                display: "inline-block",
                flexShrink: 0,
                animation: "spin 0.8s linear infinite",
              }}
            />
          ) : session.presence === "awaiting" || session.presence === "delegating" ? (
            // 空心：不在跑，但也不是"全闲"。两档文案分开 —— 「等你回答」是让用户做事，
            // 「子代理运行中」是让用户等，混成一句两边都会误读。
            <span
              aria-label={t(session.presence === "awaiting" ? "sessionList.awaitingAnswer" : "sessionList.delegating")}
              title={t(session.presence === "awaiting" ? "sessionList.awaitingAnswer" : "sessionList.delegating")}
              style={{
                width: "8px",
                height: "8px",
                borderRadius: "999px",
                flexShrink: 0,
                boxSizing: "border-box",
                border: `1.5px solid ${effectiveNodeColor || "var(--accent-color)"}`,
                background: "transparent",
                // 空心圆整个是边框，压得太狠就看不清了；实心版那个 0.18 是给实心块用的。
                animation: "mindfs-hollow-pulse 2.2s ease-in-out infinite",
              }}
            />
          ) : session.pending ? (
            <span
              aria-label={t("sessionList.replying")}
              title={t("sessionList.replying")}
              style={{
                width: "8px",
                height: "8px",
                borderRadius: "999px",
                flexShrink: 0,
                boxSizing: "border-box",
                border: `1.5px solid ${effectiveNodeColor || "var(--accent-color)"}`,
                background: effectiveNodeColor || "var(--accent-color)",
                animation: "mindfs-bound-pulse 2.2s ease-in-out infinite",
                boxShadow: `0 0 0 1.5px ${hexToRgbaApp(effectiveNodeColor || "var(--accent-color)", 0.14)}`,
              }}
            />
          ) : (
            <span
              style={{
                fontSize: "10px",
                color: "var(--text-secondary)",
                opacity: 0.8,
                whiteSpace: "nowrap",
                textAlign: "right",
              }}
            >
              {formatTime(
                isClosed && session.closed_at
                  ? session.closed_at
                  : session.updated_at || "",
                locale,
                t("time.justNow"),
              )}
            </span>
          )}
        </div>
      ) : null}

      <SessionCardOverflowMenu
        session={session}
        menuRef={menuRef}
        menuOpen={menuOpen}
        isPinned={isPinned}
        isArchived={isArchived}
        selected={selected}
        syncing={syncing}
        storedName={storedName}
        onToggle={() => setMenuOpen((open) => !open)}
        onClose={() => setMenuOpen(false)}
        onPin={onPin}
        onSync={onSync}
        onRename={(name) => {
          setDraftName(name);
          setEditing(true);
        }}
        onArchive={onArchive}
        onDelete={onDelete}
      />
    </div>
  );
}

// memo 化 SessionCard：父组件（SessionList / MultiProjectSessionList）重渲染时，
// 若 props 引用未变则跳过整卡重渲染（含 useI18n / 多个 useEffect）。
export const SessionCardMemo = memo(SessionCard);
