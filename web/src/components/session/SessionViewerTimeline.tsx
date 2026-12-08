import { useMemo, useState } from "react";
import type { Dispatch, MutableRefObject, SetStateAction } from "react";
import type { TimelineItem } from "../../hooks/useSessionStream";
import type { TurnMeta } from "../../hooks/sessionBlocks";
import type { RelatedFile } from "../../shared/sessionTypes";
import type { Locale, MessageKey } from "../../i18n/index";
import { useReportError } from "../../hooks/useReportError";
import { useSessionViewerTimelineActions } from "./useSessionViewerTimelineActions";
import { useTurnCopyAction } from "./useTurnCopyAction";
import { copyText } from "../../platform/clipboard";
import { formatSessionDuration } from "../../shared/sessionDuration";
import { SessionViewerThoughtItem } from "./SessionViewerThoughtItem";
import { renderToolTimelineItem } from "./sessionViewerToolTimelineHelpers";
import type { ToolCallViewCache } from "../stream/useToolCallCard";
import { renderAuxiliaryTimelineItem } from "./sessionViewerAuxiliaryTimelineHelpers";
import { SessionViewerUserMessage } from "./SessionViewerUserMessage";
import { SessionViewerAssistantMessage } from "./SessionViewerAssistantMessage";
import { SessionViewerTurnActions } from "./SessionViewerTurnActions";
import {
  collectCompletedTurnEndIndices,
  extractUploadAttachments,
  formatTime,
  stripImageAttachmentTokens,
  stripUploadAttachmentTokens,
  timelineItemSpacing,
  turnFooterMarginTop,
} from "./sessionViewerFormat";
import { ActionApprovalCard } from "./ActionApprovalCard";
import type { ActionApproval, ApprovalDecision } from "../../shared/approvalTypes";

/** 工具调用如果触发了审批，后端把最新审批卡挂在 toolCall.meta.approval 上。 */
function approvalFromMeta(meta: Record<string, unknown> | undefined): ActionApproval | null {
  const raw = meta?.approval;
  if (raw && typeof raw === "object" && typeof (raw as ActionApproval).id === "string") {
    return raw as ActionApproval;
  }
  return null;
}

/** 单张审批卡槽：自己持有这一次决策的乐观状态，decide 由时间线 hook 注入服务调用。 */
function ApprovalCardSlot({
  approval,
  decide,
}: {
  approval: ActionApproval;
  decide: (id: string, decision: ApprovalDecision) => Promise<{ approval: ActionApproval }>;
}) {
  const [current, setCurrent] = useState(approval);
  const [deciding, setDeciding] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const onDecide = async (decision: ApprovalDecision) => {
    setDeciding(true);
    setError(null);
    try {
      setCurrent((await decide(current.id, decision)).approval);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setDeciding(false);
    }
  };
  return (
    <>
      <ActionApprovalCard approval={current} deciding={deciding} onDecide={onDecide} />
      {error ? <div style={{ fontSize: 12, color: "#dc2626", marginTop: 4 }}>{error}</div> : null}
    </>
  );
}

export type SessionViewerTimelineProps = {
  timeline: TimelineItem[];
  timelineItemMeta: Array<{ userIndex: number; prevUserTs: string | undefined }>;
  locale: Locale;
  rootId?: string | null;
  rootPath?: string | null;
  sessionKey: string | null;
  sessionAgent?: string;
  activeAskUserCallId: string;
  onAskUserAnswer?: (input: any) => void | Promise<void>;
  onFileClickRef: MutableRefObject<((file: RelatedFile & { name?: string }) => void) | undefined>;
  onEditUserMessage?: (content: string) => void;
  onForkAgentMessage?: (seq: number) => void | Promise<void>;
  savedPromptKeys: Record<string, true>;
  copiedMessageKeys: Record<string, true>;
  copyResetTimersRef: MutableRefObject<Record<string, number>>;
  setSavedPromptKeys: Dispatch<SetStateAction<Record<string, true>>>;
  setCopiedMessageKeys: Dispatch<SetStateAction<Record<string, true>>>;
  t: (key: MessageKey) => string;
  themeColor: string;
  userMetaButtonStyle: React.CSSProperties;
  /**
   * 最新一个已完成轮次的下标：它的控件行恒定交给消息流尾行（与状态条同一行），
   * 时间线里不再重复画。其它已完成轮次各自保留控件行；运行中职由尾行的等待提示接管。
   */
  skipActionsAtIndex?: number;
  /**
   * 虚拟化回调（CUSTOM(G-JT)）。给出时只渲染视口内的条目，屏外条目由上下占位高
   * 代替；不给则全量渲染（少条目路径与既有的源码级测试都走这条）。
   */
  virtual?: SessionViewerTimelineVirtual | null;
  /**
   * 工具卡展开态与已拉详情（CUSTOM(G-AT)）。按会话存活，虚拟化卸载/重挂时恢复原状。
   */
  toolViewCache?: ToolCallViewCache;
};

export type SessionViewerTimelineVirtual = {
  items: Array<{ index: number; key: React.Key; start: number }>;
  totalSize: number;
  measureElement: (node: Element | null) => void;
};

export function SessionViewerTimeline({
  timeline, timelineItemMeta, locale, rootId, rootPath, sessionKey,
  sessionAgent, activeAskUserCallId, onAskUserAnswer, onFileClickRef,
  onEditUserMessage, onForkAgentMessage, savedPromptKeys, copiedMessageKeys,
  copyResetTimersRef, setSavedPromptKeys, setCopiedMessageKeys, t, themeColor,
  userMetaButtonStyle, skipActionsAtIndex = -1, virtual = null, toolViewCache,
}: SessionViewerTimelineProps) {
  const reportError = useReportError();
  const { savePrompt, decideApproval } = useSessionViewerTimelineActions();
  const turnCopy = useTurnCopyAction({
    copiedMessageKeys,
    copyResetTimersRef,
    setCopiedMessageKeys,
    t,
  });
  const makePromptKey = (item: Extract<TimelineItem, { type: "user_text" | "assistant_text" }>) =>
    `${item.id}\n${item.timestamp || ""}\n${item.content || ""}`;

  // 控件行的位置由「轮次身份」唯一决定：每个已完成轮次只在它最后一行的位置画一次。
  // 最新那一轮恒定跳过，尾行空闲时画控件、运行时画等待提示，两态互斥。
  const lastIndexByTurn = useMemo(
    () => collectCompletedTurnEndIndices(timeline),
    [timeline],
  );

  const renderTimelineItem = (item: TimelineItem, idx: number, spacing = "0") => {
    const timelineItemKey = item.id || `${item.type}-${idx}`;
    const isUser = item.type === "user_text";
    const itemMeta = timelineItemMeta[idx];
    const turnMeta = item.turnMeta;
    const showActions =
      !!turnMeta?.completed &&
      lastIndexByTurn.get(turnMeta.turnKey) === idx &&
      idx !== skipActionsAtIndex;
    const actions = showActions && turnMeta
      ? renderTurnActions(item, turnMeta, itemMeta.prevUserTs)
      : null;

    if (item.type === "empty_turn") {
      return (
        <div
          data-timeline-key={timelineItemKey}
          data-session-seq={item.seq}
          style={{
            margin: `${spacing}`,
            padding: "6px 10px",
            borderRadius: "8px",
            border: "1px dashed rgba(100,116,139,0.35)",
            color: "var(--text-secondary)",
            fontSize: "12px",
            lineHeight: 1.5,
          }}
        >
          {t("session.emptyTurnNoContent")}
        </div>
      );
    }
    if (item.type === "thought") {
      return <>{<SessionViewerThoughtItem item={item} timelineItemKey={timelineItemKey} spacing={spacing} />}{actions}</>;
    }
    if (item.type === "tool") {
      const approval = approvalFromMeta(item.toolCall.meta);
      return (
        <>
          {approval ? (
            <div key={`${timelineItemKey}-approval`} style={{ marginBottom: spacing }}>
              <ApprovalCardSlot approval={approval} decide={decideApproval} />
            </div>
          ) : null}
          {renderToolTimelineItem({ item, timelineItemKey, spacing, rootId, rootPath, sessionKey, sessionAgent, activeAskUserCallId, onAskUserAnswer, toolViewCache })}
          {actions}
        </>
      );
    }
    if (item.type === "tool_group" || item.type === "todo" || item.type === "plan" || item.type === "compact") {
      return <>{renderAuxiliaryTimelineItem({ item, timelineItemKey, spacing, rootId, rootPath, sessionKey, toolViewCache })}{actions}</>;
    }
    const userMessageIndex = isUser ? itemMeta.userIndex : undefined;
    const time = formatTime(item.timestamp, locale);
    const uploadAttachments = isUser ? extractUploadAttachments(item.content || "") : [];
    const imageAttachments = uploadAttachments.filter((attachment) => attachment.isImage);
    const displayContent = isUser ? stripImageAttachmentTokens(item.content || "") : item.content || "";
    const promptSaveContent = isUser ? stripUploadAttachmentTokens(item.content || "") : "";
    const promptKey = makePromptKey(item);
    const userMessageWidth = imageAttachments.length > 0 ? "min(320px, 100%)" : "auto";
    return (
      <div key={timelineItemKey} data-session-seq={item.seq || undefined} data-user-message-index={userMessageIndex} style={{ marginTop: spacing, alignSelf: isUser ? "flex-end" : "flex-start", width: isUser ? userMessageWidth : "100%", maxWidth: isUser ? "80%" : "100%", minWidth: 0, position: "relative", display: "flex", flexDirection: "column" }}>
        {isUser ? <SessionViewerUserMessage {...{ item, time, spacing, timelineItemKey, rootId, rootPath, displayContent, promptSaveContent, promptKey, promptSaved: !!savedPromptKeys[promptKey], copySucceeded: !!copiedMessageKeys[promptKey], imageAttachments, userMessageWidth, hasRichUserAttachments: imageAttachments.length > 0, onFileClickRef, onEditUserMessage, savePrompt, copyText, reportError, setSavedPromptKeys, setCopiedMessageKeys, copyResetTimersRef, pendingAck: item.pendingAck, t, themeColor, userMetaButtonStyle }} /> : <SessionViewerAssistantMessage {...{ item, rootId, onFileClickRef }} />}
        {actions}
      </div>
    );
  };

  /**
   * 一轮的控件行：复制 / fork / 完成时间。
   *
   * 身份用 turnKey（`s<seq>`），不再用「条目 id + 时间戳」—— 同轮多个条目、分组卡、
   * 缓存重建都只会得到同一个 key，复制反馈不会因为收尾条目换了而丢失或重复。
   * 最新一轮不在这里画：底部尾行把它与状态条排在同一行（见 SessionViewer）。
   */
  const renderTurnActions = (item: TimelineItem, meta: TurnMeta, prevUserTs: string | undefined) => {
    const { copied, onCopy } = turnCopy(meta);
    const seq = Number(meta.seq || 0);
    const onFork =
      seq > 0 && onForkAgentMessage
        ? () => {
            void onForkAgentMessage(seq);
          }
        : undefined;
    return (
      <SessionViewerTurnActions
        time={formatTime(meta.timestamp, locale)}
        durationLabel={formatSessionDuration(prevUserTs, meta.timestamp)}
        copied={copied}
        t={t}
        themeColor={themeColor}
        userMetaButtonStyle={userMetaButtonStyle}
        marginTop={turnFooterMarginTop(item)}
        onCopy={onCopy}
        onFork={onFork}
      />
    );
  };

  if (!virtual) {
    return <>{timeline.map((item, idx) => renderTimelineItem(item, idx, timelineItemSpacing(idx > 0 ? timeline[idx - 1] : null, item)))}</>;
  }

  // 虚拟化路径：容器撑到总高度，只挂载视口内的条目，按 start 绝对定位。
  // `overflowAnchor: none` 是必须的 —— 浏览器默认的滚动锚定会在条目高度被测量
  // 修正时反向补偿 scrollTop，与本库自身的 scrollAdjustments 叠加后表现为抖动。
  return (
    <div style={{ position: "relative", width: "100%", height: virtual.totalSize, overflowAnchor: "none" }}>
      {virtual.items.map((row) => {
        const item = timeline[row.index];
        if (!item) return null;
        return (
          <div
            key={row.key}
            data-index={row.index}
            data-timeline-key={String(row.key)}
            ref={virtual.measureElement}
            style={{
              position: "absolute",
              top: 0,
              left: 0,
              width: "100%",
              transform: `translateY(${row.start}px)`,
              display: "flex",
              flexDirection: "column",
            }}
          >
            {renderTimelineItem(item, row.index, timelineItemSpacing(row.index > 0 ? timeline[row.index - 1] : null, item))}
          </div>
        );
      })}
    </div>
  );
}
