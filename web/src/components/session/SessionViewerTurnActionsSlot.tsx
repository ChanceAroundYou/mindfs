import React from "react";
import type { Dispatch, MutableRefObject, ReactNode, SetStateAction } from "react";
import type { TimelineItem } from "../../hooks/useSessionStream";
import type { MessageKey, Locale } from "../../i18n/index";
import { formatSessionDuration } from "../../shared/sessionDuration";
import { SessionViewerActionRow } from "./SessionViewerActionRow";
import { SessionViewerTurnActions } from "./SessionViewerTurnActions";
import { useTurnCopyAction } from "./useTurnCopyAction";
import { formatTime, resolveSessionTailDisplay } from "./sessionViewerFormat";

/**
 * 底部尾行的左侧内容：**就在最后一项收尾**的已完成轮次的复制 / fork / 完成时间。
 *
 * 历史轮次的控件行仍在时间线各自的收尾位置；只有尾轮统一提到尾行，与右侧状态条同排。
 * 行骨架与历史轮完全同一份（`SessionViewerTurnActions` → `SessionViewerActionRow`）。
 * 间距和「哪一轮算尾轮」都由 `selectSessionTail` 从时间线最后一项统一算出，本组件
 * 不再自行推断，避免「最后一项是 user_text、控件却取上一条 assistant 的 -10px」。
 * 没有可接管的尾轮时仍渲染状态条，只把左槽留空；运行中/子代理运行时整条让位给等待提示。
 */
export type SessionViewerTurnActionsSlotProps = {
  timeline: TimelineItem[];
  /** `selectSessionTail` 给出的收尾下标；-1 表示左槽留空、只显示右侧状态条。 */
  turnIndex: number;
  marginTop: string;
  timelineItemMeta: Array<{ userIndex: number; prevUserTs: string | undefined }>;
  sessionUpdatedAt?: string;
  locale: Locale;
  copiedMessageKeys: Record<string, true>;
  copyResetTimersRef: MutableRefObject<Record<string, number>>;
  setCopiedMessageKeys: Dispatch<SetStateAction<Record<string, true>>>;
  t: (key: MessageKey) => string;
  themeColor: string;
  userMetaButtonStyle: React.CSSProperties;
  /** 仅最后一行传状态条；与历史轮共用行骨架，右侧只在尾行渲染。 */
  right?: ReactNode;
  onForkAgentMessage?: (seq: number) => void | Promise<void>;
};

export function SessionViewerTurnActionsSlot({
  timeline,
  turnIndex,
  marginTop,
  timelineItemMeta,
  sessionUpdatedAt,
  locale,
  copiedMessageKeys,
  copyResetTimersRef,
  setCopiedMessageKeys,
  t,
  themeColor,
  userMetaButtonStyle,
  right,
  onForkAgentMessage,
}: SessionViewerTurnActionsSlotProps) {
  const turnCopy = useTurnCopyAction({
    copiedMessageKeys,
    copyResetTimersRef,
    setCopiedMessageKeys,
    t,
  });
  const item = turnIndex >= 0 ? timeline[turnIndex] : null;
  const meta = item?.turnMeta;
  if (!item || !meta?.completed) {
    // 尾轮不存在时状态条仍要常驻；左右骨架与有控件时完全一致，只是左槽为空。
    return (
      <SessionViewerActionRow
        testId="session-bottom-bar"
        marginTop={marginTop}
        right={right}
      />
    );
  }

  const { copied, onCopy } = turnCopy(meta);
  const tailDisplay = resolveSessionTailDisplay(sessionUpdatedAt, meta.timestamp);
  const seq = Number(meta.seq || 0);
  const onFork =
    seq > 0 && onForkAgentMessage
      ? () => {
          void onForkAgentMessage(seq);
        }
      : undefined;

  return (
    <SessionViewerTurnActions
      time={formatTime(tailDisplay.timestamp, locale)}
      durationLabel={
        tailDisplay.hasNewerSessionActivity
          ? ""
          : formatSessionDuration(
              timelineItemMeta[turnIndex]?.prevUserTs,
              meta.timestamp,
            )
      }
      copied={copied}
      t={t}
      themeColor={themeColor}
      userMetaButtonStyle={userMetaButtonStyle}
      marginTop={marginTop}
      right={right}
      onCopy={onCopy}
      onFork={onFork}
    />
  );
}
