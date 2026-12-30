import { projectAccentStyle } from "../../shared/styles";
import { useConfirmedSteer, useSteerOverlay } from "./useConfirmedSteer";
import { useBackgroundActivity, useSessionActivity } from "../../shared/sessionActivity";
import { scopeSessionKey } from "../../shared/scope";
import { useNodeRegistry } from "../../hooks/useNodeRegistry";
import React, { memo, useEffect, useMemo, useRef, useState } from "react";
import { useSessionStream, type TimelineItem } from "../../hooks/useSessionStream";
import { useTargetSeqScroll } from "./useTargetSeqScroll";
import { buildTimelineItemMeta } from "./buildTimelineItemMeta";
import { useSessionTimelineVirtualizer } from "./useSessionTimelineVirtualizer";
import { useSessionWindowApply } from "./useSessionWindowApply";
import { useSessionViewerScrollPositionEffects, useSessionViewerScrollState, useSessionViewerStickinessEffect } from "./useSessionViewerScroll";
import { useSelectionContainment } from "../../hooks/useSelectionContainment";
import type { TodoUpdate } from "../../shared/sessionTypes";
import { ViewHeader } from "../../layout/ViewHeader";
// 窗口取数（SESSION_WINDOW_SIZE / getSessionWindow / setWindowedView /
// clearWindowedView / mergeSessionExchanges 的另一半）已随 2026-10-08 的拆分
// 搬进 ./useSessionWindowing，这里只剩仍被重锚定与时间线用到的这几个。
import type { ExchangeAux, SessionBlock, SessionWindowMeta } from "../../shared/sessionTypes";
import { rootBadgeButtonStyle } from "../../shared/rootBadgeStyle";
import { copyText } from "../../platform/clipboard";
import type { AgentStatus } from "../../shared/agentTypes";
import { useI18n } from "../../i18n/index";
import {
  composeWindowAndOverlay,
  computeTailOverlay,
  supplementOverlayMap,
  type OverlayExchange,
} from "../../shared/sessionOverlay";
import {
  extractUploadAttachments,
  selectSessionTail,
  formatTime,
  formatToolCallFallbackResult,
  normalizeUserMessageSummary,
  stripImageAttachmentTokens,
  stripUploadAttachmentTokens,
} from "./sessionViewerFormat";
import type { ExchangeArray, SessionItem, SessionViewerProps } from "./sessionViewerTypes";
import { useSessionWindowing } from "./useSessionWindowing";
import { SessionViewerSlashCommandResult } from "./SessionViewerSlashCommandResult";
import { SessionViewerHeader } from "./SessionViewerHeader";
import { SessionViewerLoadingState } from "./SessionViewerLoadingState";
import { SessionViewerWaitingIndicator, hasSessionWaitingIndicator } from "./SessionViewerWaitingIndicator";
import { SessionViewerStatusBar } from "./SessionViewerStatusBar";
import { SessionViewerActionRow } from "./SessionViewerActionRow";
import { SessionViewerTurnActionsSlot } from "./SessionViewerTurnActionsSlot";
import { SessionViewerFloatingControls } from "./SessionViewerFloatingControls";
import { buildUserMetaButtonStyle, sessionViewerAnimationStyles } from "./sessionViewerStyles";
import { SessionViewerTimeline } from "./SessionViewerTimeline";
import { SessionPendingApprovals } from "./SessionPendingApprovals";
import { useUserMessageSummaries } from "./useUserMessageSummaries";
import { findActiveAskUserCallId } from "./sessionViewerAskUser";
import { useSessionViewerExchangeProjection } from "./useSessionViewerExchangeProjection";
import type { ToolCallViewCache } from "../stream/useToolCallCard";
// CUSTOM(G-AT): tool_group 由时间线渲染器统一处理，保持 fork 的分组显示语义。
function SessionViewerInner({
  session,
  presence = "idle",
  loading = false,
  slashCommandResult = null,
  rootId,
  rootDisplayName,
  rootPath,
  rootColor,
  interactionMode = "main",
  targetSeq = 0,
  targetSeqRequestKey = "",
  onFileClick,
  onRootClick,
  onAskUserAnswer,
  onEditUserMessage,
  onForkAgentMessage,
  agents,
  composerOverlayInset = 0,
  externalHistory, scrollContainerRef, headerMenu = null, headerWorktree = null,
}: SessionViewerProps) {
  const { locale, t } = useI18n();
  const { mergeVisibleExchanges, keepPersistedExchanges } = useSessionViewerExchangeProjection();
  const [savedPromptKeys, setSavedPromptKeys] = useState<Record<string, true>>(
    {},
  );
  const [copiedMessageKeys, setCopiedMessageKeys] = useState<
    Record<string, true>
  >({});
  const scrollEndRef = useRef<HTMLDivElement>(null);
  const scrollRef = useRef<HTMLDivElement>(null);
  // ponytail: drawer now uses inner scroll container (upstream 6247756: BottomSheet overflow:hidden, inner overflow:auto)
  // outer drawerScrollRef is kept for BottomSheet sizing only, not for stick-to-bottom.
  const activeScrollRef = scrollRef;
  // CUSTOM(G-MA)：拖选复制只认正文。向上拖出滚动容器时浏览器会把选区扩到会话
  // 标题栏和上方全部正文，这里把越界的那一端拉回本容器边界（见 shared/selectionClamp）。
  useSelectionContainment(scrollRef);
  const onFileClickRef = useRef(onFileClick);
  const copyResetTimersRef = useRef<Record<string, number>>({});
  // External exchanges run through the same overlay with an empty managed window.
  const sessionKey = externalHistory ? null : session?.key || session?.session_key || null;
  // CUSTOM(G-AT)：工具卡的展开态与已拉到的详情按会话存活，虚拟化卸载/重挂时才能恢复
  // （否则滚出视口再滚回来，展开的卡片合上、详情重新请求）。`976a5d0f` 合上游 v0.5.5 时
  // 这段随 `SessionViewer.tsx` 整体替换丢失，`useToolCallCard` 的 viewCache 参数成了死代码。
  const toolViewCache = useMemo<ToolCallViewCache>(
    () => ({ expanded: new Map(), details: new Map() }),
    [rootId, sessionKey],
  );
  // 会话归属节点：窗口拉取/图片等请求须路由到会话所在节点。同名根（如两台机器都有
  // root "mindfs"）仅凭裸 rootId 查裸键映射会串到另一节点（实测窗口 GET 404）。
  const sessionNodeId =
    String((session as any)?._nodeId || "").trim() || undefined;
  const { activeId } = useNodeRegistry();
  const managedBackground = useBackgroundActivity(scopeSessionKey(sessionNodeId || activeId, rootId || "", sessionKey || ""));
  const backgroundActivity = externalHistory ? !!externalHistory.backgroundActive : managedBackground;
  const managedActivity = useSessionActivity(scopeSessionKey(sessionNodeId || activeId, rootId || "", sessionKey || ""));
  const activity = externalHistory ? externalHistory.activity : managedActivity;
  // 首帧展示已有会话窗口，随后拉取最新窗口。
  const [visibleExchanges, setVisibleExchanges] = useState<ExchangeArray>(
    () => (!externalHistory && Array.isArray(session?.exchanges) ? session.exchanges : []),
  );
  const [visibleAux, setVisibleAux] = useState<Record<string, ExchangeAux[]>>(
    () => session?.exchange_aux || {},
  );
  // 正文块（CUSTOM(G-BH)，方案 §7）。与 visibleAux 同生命周期、同合并语义：
  // 它是正文的**唯一**载体，`content` 只是块流缺失时的回退。
  const [visibleBlocks, setVisibleBlocks] = useState<Record<string, SessionBlock[]>>(
    () => (session?.blocks as Record<string, SessionBlock[]>) || {},
  );
  const [windowMeta, setWindowMeta] = useState<SessionWindowMeta>({
    total: 0,
    hasMore: false,
    minSeq: 0,
    maxSeq: 0,
  });
  const [loadingMore, setLoadingMore] = useState(false);
  const topSentinelRef = useRef<HTMLDivElement>(null);
  const isPrependingRef = useRef(false);
  const isAwaiting = !!(session as any)?.pending;
  // 方案 C：overlay 尾巴 = App 缓存里「窗口尚未覆盖」的条目，只读派生、永不合并回窗口。
  // 窗口是唯一持久化源，只在 init 拉取 / 翻页前插 / 重锚定（_windowMeta）时整体替换。
  //
  // 持久行只认「比窗口最新一条更新」的：下界由 computeTailOverlay 从 visibleExchanges 现算，
  // 不持有水位状态。手点「同步」时回包是 afterSeq 之后的整段历史（缓存缺失时就是整个会话），
  // App 缓存会因此装着窗口以下的几百条行；若把「不在窗口里」当成「新尾巴」，它们会被全部
  // 追加到窗口之后，又因为不在 visibleBlocks 里、`content` 恒空而各自退化成没有正文的
  // 尾部行（旧实现还会再画一条只有页脚的控件行）—— 就是「同步后底部一大堆控件」。
  // 窗口以下的持久行一律交给 applyWindow（上翻分页）。
  //
  // 为什么不用 windowMeta 当这个下界：loadMore 与 targetSeq 取窗都会用旧/中段窗口的 meta
  // 覆盖它，拿它当「会话最新 seq」会塌回旧值（曾导致按位次裁剪错算并把实时流式内容一起
  // slice 掉）。瞬时行（seq==0）按 mindfs_id + 角色类别与窗口对账；文本相似不能证明相同。
  // 只读派生不写回缓存，避免覆盖其它标签页可能正在流式写入的持久化缓存。
  // 持久行按 seq；无身份的瞬时行继续保留，确保实时正文与思考不会被丢。
  const tailOverlay = useMemo(
    () =>
      computeTailOverlay({
        exchanges: session?.exchanges as OverlayExchange[] | undefined,
        visibleExchanges: visibleExchanges as OverlayExchange[],
      }),
    [session?.exchanges, visibleExchanges],
  );
  // CUSTOM(G-SJ)：合并规则（持久行按 seq 去重、瞬时行按对象同一性去重）收在
  // composeWindowAndOverlay 里；窗口态与 overlay 可能持有同一 seq 的不同对象。
  const composedExchanges = useMemo(
    () => composeWindowAndOverlay(visibleExchanges as OverlayExchange[], tailOverlay) as unknown as ExchangeArray,
    [visibleExchanges, tailOverlay],
  );
  // overlay 行的正文块 / aux 住在会话级映射里（窗口没拉过它们）。只补窗口缺的键 ——
  // 同一 seq 两个 revision 并存会让正文与工具卡重复。
  const overlaySeqs = useMemo(
    () => tailOverlay.map((ex) => Number(ex?.seq || 0)).filter((seq) => seq > 0),
    [tailOverlay],
  );
  const mergeSteerBlocks = useConfirmedSteer(rootId, sessionKey, sessionNodeId, activeId, visibleExchanges, setVisibleBlocks);
  const effectiveAux = useMemo(
    () => supplementOverlayMap(visibleAux, session?.exchange_aux, overlaySeqs) || visibleAux,
    [visibleAux, session?.exchange_aux, overlaySeqs],
  );
  const effectiveBlocks = useMemo(
    () =>
      supplementOverlayMap(
        visibleBlocks,
        session?.blocks as Record<string, SessionBlock[]> | undefined,
        overlaySeqs,
      ) || visibleBlocks,
    [visibleBlocks, session?.blocks, overlaySeqs],
  );
  const streamBlocks = useSteerOverlay(rootId, sessionKey, sessionNodeId || activeId, composedExchanges, effectiveBlocks);
  const { timeline, isStreaming, streamVersion, streamStatusText } = useSessionStream(
    sessionKey,
    composedExchanges,
    effectiveAux,
    isAwaiting,
    streamBlocks,
    !!externalHistory,
  );
  // CUSTOM(G-AU): 原先在 timeline.map 里对每个 user 项做「切前缀再 filter 数 user」、
  // 对每个 assistant 项做 previousUserTimestamp 反向扫描 —— 两处都是 O(n²)，
  // 且每轮渲染都重算（流式输出 33 次/秒）。改成一次 O(n) 前向扫描，渲染里只查表。
  const timelineItemMeta = useMemo(() => buildTimelineItemMeta(timeline as any), [timeline]);
  // 时间线虚拟化（CUSTOM(G-JT)）：屏外条目不挂载；用户消息导航与 targetSeq 跳转
  // 都改走同一份索引，避免「画出来的」与「跳过去的」两套口径。
  const timelineNav = useSessionTimelineVirtualizer({
    timeline,
    timelineItemMeta,
    externalHistory: !!externalHistory,
    scrollRef,
    sessionKey,
  });
  const {
    shouldStickToBottomRef, navigating, targetSeqScrollKeyRef,
    showJumpToLatest,
    setShowJumpToLatest, viewportStickFrameRef,
    stickSessionToBottom,
  } = useSessionViewerScrollState(activeScrollRef);
  useEffect(() => {
    onFileClickRef.current = onFileClick;
  }, [onFileClick]);
  useEffect(() => {
    setSavedPromptKeys({});
    setCopiedMessageKeys({});
    Object.values(copyResetTimersRef.current).forEach((timer) =>
      window.clearTimeout(timer),
    );
    copyResetTimersRef.current = {};
  }, [sessionKey]);
  const applyWindow = useSessionWindowApply({
    mergeVisibleExchanges,
    mergeSteerBlocks,
    setVisibleExchanges,
    setVisibleAux,
    setVisibleBlocks,
    setWindowMeta,
  });
  const ready = useSessionWindowing({ navigating,
    session, sessionKey, sessionNodeId, rootId, windowMeta, loadingMore, applyWindow, mergeSteerBlocks,
    setVisibleExchanges, setVisibleAux, setVisibleBlocks, setWindowMeta, setLoadingMore, setShowJumpToLatest,
    shouldStickToBottomRef, isPrependingRef, activeScrollRef, scrollRef, topSentinelRef,
    stickSessionToBottom,
  });
  // 方案 C 重锚定（done/重连）：App 侧 restoreActiveSession 替换缓存并附 _windowMeta/_anchoredAt；
  // 此处按锚点一次性原子换窗——窗口整体替换，overlay 尾巴自然清空（缓存尾巴已被 App 清掉）。
  // 旧锚点不重复应用（App 的 spread 会把 _windowMeta 带到后续 cache 对象上）。
  const lastAppliedAnchorRef = useRef<{ key: string | null; at: number }>({
    key: null,
    at: -1,
  });
  useEffect(() => {
    const anchorAt = Number((session as any)?._anchoredAt || 0);
    const anchorMeta = (session as any)?._windowMeta as
      | SessionWindowMeta
      | undefined;
    if (!anchorAt || !anchorMeta || !sessionKey) {
      return;
    }
    const last = lastAppliedAnchorRef.current;
    if (last.key === sessionKey && last.at >= anchorAt) {
      return;
    }
    lastAppliedAnchorRef.current = { key: sessionKey, at: anchorAt };
    // 锚点载荷是 App 的整份缓存：持久化行 + 尚未落盘的瞬时行（无正 seq，见 App.loadSession 的
    // [...incoming.filter(seq>0), ...localTransient]）。窗口态只能装持久化行 ——
    // 瞬时行归 overlay 管，混进窗口后 overlay 会再输出一遍，同一段正文渲染两次
    // （实测 2026-09-17：ask 触发后 ask 上下各一块同样的分析文本，重开会话必现）。
    const anchorExchanges = keepPersistedExchanges(Array.isArray((session as any)?.exchanges)
      ? ((session as any).exchanges as ExchangeArray)
      : ([] as ExchangeArray));
    applyWindow(
      {
        session: { ...(session as any), exchanges: anchorExchanges },
        meta: anchorMeta,
      },
      { keepOlder: true },
    );
  }, [session, sessionKey, applyWindow, keepPersistedExchanges]);
  useEffect(() => {
    return () => {
      Object.values(copyResetTimersRef.current).forEach((timer) =>
        window.clearTimeout(timer),
      );
      copyResetTimersRef.current = {};
      if (viewportStickFrameRef.current !== null) {
        window.cancelAnimationFrame(viewportStickFrameRef.current);
        viewportStickFrameRef.current = null;
      }
    };
  }, []);
  const { cancelTargetSeqScroll, jumpToCurrentTurn } = useTargetSeqScroll({
    identity: externalHistory?.readingKey || (sessionKey ? scopeSessionKey(sessionNodeId || activeId, rootId || "", sessionKey) : ""),
    rootId, sessionKey, sessionNodeId, targetSeq, targetSeqRequestKey, timeline, windowMeta, loading,
    activeScrollRef, targetSeqScrollKeyRef, shouldStickToBottomRef, navigating, ready,
    externalHistory, navigation: timelineNav, applyWindow, isPrependingRef,
  });
  useSessionViewerScrollPositionEffects({
    activeScrollRef, interactionMode, isPrependingRef,
    scrollEndRef, sessionKey,
    timelineLength: timeline.length,
    timelineTailId: (timeline as any[])[(timeline as any[]).length - 1]?.id || "",
    isStreaming, streamVersion, slashCommandResult, shouldStickToBottomRef,
    viewportStickFrameRef, stickSessionToBottom,
  });
  const {
    userMessageSummaries,
    userSummaryOpen,
    userSummaryRootRef,
    userSummaryListRef,
    currentUserMessageIndex,
    refreshCurrentUserMessageIndex,
    scrollToUserMessageSummary,
    setUserSummaryHoverOpen,
    setUserSummaryPinnedOpen,
  } = useUserMessageSummaries({
    timeline,
    t,
    sessionKey,
    activeScrollRef,
    shouldStickToBottomRef,
    cancelTargetSeqScroll,
    navigation: timelineNav,
  });
  useSessionViewerStickinessEffect({
    activeScrollRef, refreshCurrentUserMessageIndex, sessionKey,
    shouldStickToBottomRef, setShowJumpToLatest, navigating,
  });


  // 底部关联文件面板已移除（G-SK）：AskUser 卡片仍需要识别「当前在等回答的那一问」。
  // 只认时间线上的 ask 工具调用状态。会话行的 aux_flags 会被回合结束/新一轮清位，
  // 进程内 pending 刷新后会丢；两者都不能再当卡片活跃判据（2026-11-30）。
  const activeAskUserCallId = useMemo(
    () => findActiveAskUserCallId(timeline),
    [timeline],
  );

  if (!session) {
    return (
      <div
        style={{
          padding: "40px",
          textAlign: "center",
          color: "var(--text-secondary)",
        }}
      >
        {t("session.empty")}
      </div>
    );
  }

  const displayName =
    session.name ||
    session.purpose ||
    session.key ||
    session.session_key ||
    "Session";
  const hasVisibleTimeline = timeline.length > 0;
  const themeColor = String(rootColor || "").trim() || "var(--accent-color)";
  const userMetaButtonStyle = buildUserMetaButtonStyle(themeColor);
  const headerHistory = {
    userMessageSummaries, userSummaryOpen, userSummaryRootRef, userSummaryListRef,
    currentUserMessageIndex, refreshCurrentUserMessageIndex, scrollToUserMessageSummary,
    setUserSummaryHoverOpen, setUserSummaryPinnedOpen, windowMeta, visibleExchanges, themeColor,
  };
  const isDelegating = !isAwaiting && presence === "delegating";
  const isAwaitingAnswer = !isAwaiting && presence === "awaiting";
  // 等待提示占用尾行时，所有已完成回复的操作均留在各自的时间线位置。
  const showWaiting = hasSessionWaitingIndicator({
    isAwaiting,
    isStreaming,
    isDelegating,
    isAwaitingAnswer,
    isBackgroundActive: backgroundActivity,
  });
  // 尾行永远追加在时间线最后一项之后：间距只看最后一项；左侧控件只接管「就在最后一项
  // 收尾」的已完成轮。刚发出消息就停止时最后一项是 user_text，上一条 assistant 的控件
  // 留在原位，尾行只剩状态条，不会再把用户消息的控件行盖住。
  const tail = selectSessionTail(timeline, showWaiting, !isAwaiting && !isStreaming && !isDelegating && !isAwaitingAnswer && backgroundActivity);
  const tailActionsIndex = tail.actionsIndex;
  const tailSkipIndex = tail.skipActionsIndex;
  const tailMarginTop = tail.marginTop;
  // 首屏骨架期间还没有任何会话数据：此时 presence/agent/model 都只是默认值，
  // 渲染尾行会闪出「等待响应 + 默认模型」的假状态。骨架阶段整条尾行不出现，
  // 等首屏数据落地（或加载结束）再显示。
  const showTailRow = !(loading && !hasVisibleTimeline);
  // 运行中与空闲共用同一个右侧状态条实例，避免两条渲染路径各自改字段。
  const tailStatus = (
    (!externalHistory || externalHistory.status || externalHistory.statusNotice) && <SessionViewerStatusBar
      exchanges={externalHistory?.status ? [{ ...externalHistory.status, role: "assistant" }] : composedExchanges}
      session={session}
      agents={agents}
      themeColor={themeColor}
      fallbackInput={externalHistory?.inputLabel}
      statusNotice={externalHistory?.statusNotice}
    />
  );

  return (
    <div
      style={{
        ...projectAccentStyle(rootColor),
        flex: 1,
        minHeight: 0,
        minWidth: 0,
        display: "flex",
        flexDirection: "column",
        background: "transparent",
      }}
    >
      {interactionMode === "drawer" ? null : (
        <SessionViewerHeader nodeId={sessionNodeId || activeId} interactionMode={interactionMode} rootId={rootId} rootColor={rootColor} rootDisplayName={rootDisplayName} displayName={displayName} isDelegating={isDelegating} isAwaitingAnswer={isAwaitingAnswer} onRootClick={onRootClick} menu={headerMenu} worktree={headerWorktree} history={headerHistory} />
      )}

      {/* 滚动容器 */}
      <div style={{ flex: 1, minHeight: 0, minWidth: 0, position: "relative" }}>
        <div ref={scrollRef} style={{ flex: 1, minHeight: 0, minWidth: 0, height: "100%", overflowY: "auto", overflowX: "hidden", position: "relative", WebkitOverflowScrolling: "touch", overscrollBehaviorY: "contain", scrollPaddingBottom: `${composerOverlayInset + 20}px` }}>
          <div style={{
            width: "100%",
            minWidth: 0,
            display: "block",
            padding: "24px 16px 8px",
            // Project chat already has a gap below its pinned overview.
            ...(externalHistory ? { paddingTop: "4px" } : {}),
            boxSizing: "border-box",
            overflowX: "hidden",
            // CUSTOM(G-MA)：正文始终可选中——即使外层（header / 侧栏）配了
            // user-select: none，也不会顺着继承把正文一起禁掉。
            userSelect: "text",
          }} data-mindfs-session-content-width="1">
          <div style={{ width: "100%", minWidth: 0, margin: "0", display: "flex", flexDirection: "column" }}>
            {/* 方案 B：顶部哨兵，进入视口触发历史段加载（IntersectionObserver） */}
            <div ref={topSentinelRef} style={{ height: 1 }} aria-hidden="true" />
            <SessionViewerLoadingState loadingMore={loadingMore} loading={loading} hasVisibleTimeline={hasVisibleTimeline} />
            {externalHistory ? externalHistory.before : <SessionPendingApprovals sessionKey={sessionKey} rootId={rootId} nodeId={sessionNodeId} />}
            <SessionViewerTimeline timeline={timeline} timelineItemMeta={timelineItemMeta} locale={locale} rootId={rootId} rootPath={rootPath} sessionKey={sessionKey} sessionAgent={session?.agent} activeAskUserCallId={activeAskUserCallId} onAskUserAnswer={onAskUserAnswer} onFileClickRef={onFileClickRef} onEditUserMessage={onEditUserMessage} onForkAgentMessage={onForkAgentMessage} savedPromptKeys={savedPromptKeys} copiedMessageKeys={copiedMessageKeys} copyResetTimersRef={copyResetTimersRef} setSavedPromptKeys={setSavedPromptKeys} setCopiedMessageKeys={setCopiedMessageKeys} t={t} themeColor={themeColor} userMetaButtonStyle={userMetaButtonStyle} skipActionsAtIndex={tailSkipIndex} virtual={timelineNav.virtual} toolViewCache={toolViewCache} />
            {SessionViewerSlashCommandResult({
              slashCommandResult,
              hasVisibleTimeline,
              copiedMessageKeys,
              setCopiedMessageKeys,
              copyResetTimersRef,
              onFileClickRef,
              rootId,
              themeColor,
            })}
            {showTailRow ? (
              showWaiting ? (
                <SessionViewerActionRow
                  testId="session-bottom-bar" marginTop={tailMarginTop}
                  left={
                    <SessionViewerWaitingIndicator
                      isAwaiting={isAwaiting} isStreaming={isStreaming} isDelegating={isDelegating} isAwaitingAnswer={isAwaitingAnswer} isBackgroundActive={backgroundActivity}
                      streamStatusText={streamStatusText} sending={externalHistory?.sending} activity={isAwaiting ? activity : undefined} rootColor={rootColor} t={t}
                    />
                  }
                  right={tailStatus}
                />
              ) : (
                <SessionViewerTurnActionsSlot
                  timeline={timeline}
                  turnIndex={tailActionsIndex}
                  marginTop={tailMarginTop}
                  timelineItemMeta={timelineItemMeta} locale={locale}
                  sessionUpdatedAt={session?.updated_at}
                  copiedMessageKeys={copiedMessageKeys} copyResetTimersRef={copyResetTimersRef}
                  setCopiedMessageKeys={setCopiedMessageKeys} t={t} themeColor={themeColor}
                  userMetaButtonStyle={userMetaButtonStyle} onForkAgentMessage={onForkAgentMessage}
                  right={tailStatus}
                />
              )
            ) : null}
            <div ref={scrollEndRef} style={{ height: "1px" }} />
          </div>
          </div>
        </div>
        {<SessionViewerFloatingControls
          showJumpToLatest={showJumpToLatest} sessionKey={sessionKey} onJumpToTurn={jumpToCurrentTurn}
          composerOverlayInset={composerOverlayInset} cancelTargetSeqScroll={cancelTargetSeqScroll}
          targetSeq={targetSeq} targetSeqScrollKeyRef={targetSeqScrollKeyRef} targetSeqRequestKey={targetSeqRequestKey}
          shouldStickToBottomRef={shouldStickToBottomRef} setShowJumpToLatest={setShowJumpToLatest}
          stickSessionToBottom={stickSessionToBottom} t={t} themeColor={themeColor}
        />}
      </div>
      <style>{sessionViewerAnimationStyles}</style>
    </div>
  );
}

export const SessionViewer = memo(
  (props: SessionViewerProps) => <SessionViewerInner {...props}
    key={props.externalHistory?.readingKey || scopeSessionKey(props.session?._nodeId, props.rootId || "", props.session?.key || props.session?.session_key || "")} />,
  (prev, next) =>
    prev.externalHistory === next.externalHistory &&
    prev.session === next.session &&
    prev.loading === next.loading &&
    prev.rootId === next.rootId &&
    prev.rootColor === next.rootColor &&
    prev.rootPath === next.rootPath &&
    prev.interactionMode === next.interactionMode &&
    prev.targetSeq === next.targetSeq &&
    prev.targetSeqRequestKey === next.targetSeqRequestKey &&
    prev.composerOverlayInset === next.composerOverlayInset &&
    prev.onRootClick === next.onRootClick,
);
