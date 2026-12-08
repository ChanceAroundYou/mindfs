import { useI18n } from "../../i18n/index";
import { renderToolIcon } from "../stream/toolCallIcons";
import { taskAuxBadgeStyle, taskAuxIconScaleStyle } from "../task/taskIcons";
import { SessionStatusBadges, hasSessionStatusBadges } from "./SessionStatusBadges";
import { SessionWorktreeTag, isWorktreeActive } from "./SessionWorktreeTag";
import type { SessionItem } from "./sessionListTypes";

/**
 * 会话名上方那排状态徽标（G-AD）：worktree → 问号 → error/plan/todo/task。
 *
 * 子代理的折角是它的常驻类型图标，固定留在名字前（SessionCardIcon）；子代理不渲染
 * 任何状态徽标，所以不进入本组件，也不触发选中底色向上拓展。
 * 定位基准是 SessionCard 里那个 position:relative 的名字按钮，所以 left:0 就是
 * 「名字的左边缘」。**这一排是唯一的上方徽标来源** —— SessionCard 的选中底色靠
 * hasSessionTopBadges 决定要不要向上拓展来包住它，两边必须用同一个判据。
 *
 * 排空时整块不渲染（return null）：没徽标却留一个空盒子，等于白占一行。
 *
 * 高度上限：这排最多 14px（worktree 标签与 aux 徽标同高）。名字顶在行盒顶下方
 * 10px（行 padding 2 + 边框 1 + 盒内边距 7），所以徽标排里探出行盒上沿的是 4px
 * —— 见 TOP_BADGE_OVERHANG_PX。
 */
export function SessionCardTopBadges({
  session,
  isSubagent,
  nodeColor,
  unread = false,
}: {
  session: SessionItem;
  isSubagent: boolean;
  nodeColor?: string;
  unread?: boolean;
}) {
  const { t } = useI18n();
  if (isSubagent || !hasSessionTopBadges(session, isSubagent, unread)) {
    return null;
  }
  return (
    <span
      style={{
        position: "absolute",
        left: 0,
        bottom: "100%",
        display: "inline-flex",
        alignItems: "center",
        gap: "3px",
        whiteSpace: "nowrap",
        pointerEvents: "none",
      }}
    >
      {/* 「完成未读」排最左：它是这一行最新的信息，其余徽标描述的是持久状态。 */}
      {unread ? (
        <span
          aria-label={t("sessionList.unreadCompleted")}
          title={t("sessionList.unreadCompleted")}
          style={{
            ...taskAuxBadgeStyle(false),
            // 与项目面包屑徽标同一个底色变量（AGENTS.md §11）：亮/暗两套主题各自定义，
            // 这里的图标色是节点色，两者叠起来才读得出「这是本项目的新结果」。
            background: "var(--node-badge-bg)",
            color: nodeColor || "var(--accent-color)",
            pointerEvents: "auto",
          }}
        >
          <span style={taskAuxIconScaleStyle()}>
            <svg
              width="16"
              height="16"
              viewBox="0 0 24 24"
              fill="none"
              stroke="currentColor"
              strokeWidth="3"
              strokeLinecap="round"
              strokeLinejoin="round"
              aria-hidden="true"
            >
              <polyline points="20 6 9 17 4 12" />
            </svg>
          </span>
        </span>
      ) : null}
      <SessionWorktreeTag worktreeActive={session.worktree_active} />
      {session.aux_flags?.ask_user_waiting ? (
        <span
          aria-label={t("sessionList.awaitingUser")}
          title={t("sessionList.awaitingUser")}
          style={{ ...taskAuxBadgeStyle(true), pointerEvents: "auto" }}
        >
          <span style={taskAuxIconScaleStyle()}>{renderToolIcon("ask_user")}</span>
        </span>
      ) : null}
      {session.aux_flags?.approval_waiting ? (
        <span
          aria-label={t("task.approval.badge")}
          title={t("task.approval.badge")}
          style={{ ...taskAuxBadgeStyle(true), pointerEvents: "auto" }}
        >
          <span style={taskAuxIconScaleStyle()}>
            <svg
              width="16"
              height="16"
              viewBox="0 0 24 24"
              fill="none"
              stroke="currentColor"
              strokeWidth="2.2"
              strokeLinecap="round"
              strokeLinejoin="round"
              aria-hidden="true"
            >
              <path d="M12 3l7 3v5c0 4.5-3 8-7 10-4-2-7-5.5-7-10V6z" />
              <polyline points="9 12 11 14 15 10" />
            </svg>
          </span>
        </span>
      ) : null}
      <SessionStatusBadges auxFlags={session.aux_flags} nodeColor={nodeColor} />
    </span>
  );
}

/**
 * 「这行上方有没有徽标」—— SessionCard 决定选中底色要不要向上拓展的唯一判据。
 * 与上面的渲染分支必须同源：多算一处就会拓出一块盖着空气的深色底。
 */
export function hasSessionTopBadges(session: SessionItem, isSubagent: boolean, unread = false): boolean {
  if (isSubagent) {
    return false;
  }
  if (unread) {
    return true;
  }
  if (isWorktreeActive(session.worktree_active)) {
    return true;
  }
  if (session.aux_flags?.ask_user_waiting) {
    return true;
  }
  if (session.aux_flags?.approval_waiting) {
    return true;
  }
  return hasSessionStatusBadges(session.aux_flags);
}

/**
 * 徽标排高出名字按钮上沿的高度：徽标 14px，名字顶距按钮顶 10px，故为 4px。
 * G-TC 起这 4px 不再探出行盒 —— SessionCard 把它连同行 padding 一起常驻计入顶部留白。
 */
export const TOP_BADGE_OVERHANG_PX = 4;

/**
 * 带顶部徽标的会话行常驻增加的顶部留白 = 行 padding 2 + 徽标探出 4。
 * G-TC：这 6px 一直算进行高，只有带徽标的行才加；hover/选中只改底色，
 * 不再靠负外边距临时借位，行高恒定。容器顶部也预留同样的量，避免首行徽标被裁。
 */
export const TOP_BADGE_LIFT_PX = TOP_BADGE_OVERHANG_PX + 2;

/**
 * 列表里会话行之间的 gap，保留原有 5px 视觉节奏（G-TC 后不再承担拓位落点）。
 */
export const SESSION_ROW_GAP_PX = TOP_BADGE_OVERHANG_PX + 1;
