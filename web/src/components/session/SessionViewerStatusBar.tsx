import React, { useLayoutEffect, useRef, useState } from "react";
import type { AgentStatus } from "../../shared/agentTypes";
import type { SessionStatusExchange, SessionStatusSession } from "../../shared/sessionStatus";
import { selectSessionStatus } from "../../shared/sessionStatus";
import { AgentIcon } from "../agent/AgentIcon";
import { formatModelMeta } from "./sessionViewerFormat";
import {
  cacheHitPercent,
  CacheHitBadge,
  ContextWindowBadge,
  formatCacheHitLabel,
  formatContextWindowLabel,
} from "./SessionViewerTokenViews";

/** 状态条在窄宽度下的降级档位：0 全量，4 只剩模型。 */
export type StatusTier = 0 | 1 | 2 | 3 | 4;

export type StatusWidths = {
  model: number;
  contextFull: number;
  contextCounts: number;
  cacheFull: number;
  cacheIcon: number;
};

const STATUS_GAP = 4;

/**
 * 按实际可用宽度选最低成本档位。
 *
 * 降级顺序是用户明确要求的优先级：先隐藏上下文的百分比（保留 `161/200K` 用量计数，
 * 去掉括号），再压缩缓存命中率（只留 ♻），然后才隐藏上下文、最后隐藏缓存。
 * 所有档位都保留模型，模型自身再由 `overflow:hidden` 省略。
 */
export function chooseStatusTier(available: number, widths: StatusWidths, rowWidth = Infinity): StatusTier {
  const join = (parts: number[]) => {
    const shown = parts.filter((part) => part > 0);
    return shown.reduce((sum, part) => sum + part, 0) + Math.max(0, shown.length - 1) * STATUS_GAP;
  };
  const costs = [
    join([widths.model, widths.contextFull, widths.cacheFull]),
    join([widths.model, widths.contextCounts, widths.cacheFull]),
    join([widths.model, widths.contextCounts, widths.cacheIcon]),
    join([widths.model, widths.cacheIcon]),
    join([widths.model]),
  ];
  // 整行一半以上都是状态时省去重复的百分比，给左侧操作留出视觉间隔。
  const firstTier = costs[0] > rowWidth * 0.55 ? 1 : 0;
  for (let tier = firstTier; tier < costs.length; tier += 1) {
    if (costs[tier] <= available) {
      return tier as StatusTier;
    }
  }
  return 4;
}

export type SessionViewerStatusBarProps = {
  exchanges: readonly SessionStatusExchange[];
  session?: SessionStatusSession | null;
  agents?: AgentStatus[];
  themeColor: string;
  fallbackInput?: string;
  statusNotice?: string;
};

/**
 * 消息流最后一行右侧的状态：正在用的模型、上下文占用、缓存命中。
 *
 * 它不是固定悬浮条，随消息流滚动；只在消息流最后一行出现：
 * - 位置由 `SessionViewerActionRow` 的右槽决定（居右、不换行）；
 * - 历史轮次的控件行右侧没有状态，只有各自的复制/fork/时间；
 * - 左侧尾部在「运行中 / 子代理运行中 / 最新完成轮控件」之间互斥切换，状态条不参与切换；
 * - 数据取最新一条 agent 行（流式期是瞬时行，收尾后由持久行接替），缺字段就隐藏该项；
 *   容器本身常驻，避免「有数据才出现」造成的闪现。
 *
 * 最小高度与轮次控件里的时间标签对齐（16px），这样最后一行不会因为右槽比历史轮
 * 控件行高出一截而显得上下间距不一致。
 */
export function SessionViewerStatusBar({
  exchanges,
  session,
  agents,
  themeColor,
  fallbackInput,
  statusNotice,
}: SessionViewerStatusBarProps) {
  const noticeId = React.useId();
  const status = selectSessionStatus(exchanges, session);
  // 旧记录可能含供应商返回的真实模型名。状态栏只展示用户选择的配置档。
  const modelLabel = formatModelMeta({ ...status.model, modelDisplayName: undefined }, agents) || status.agent || "";
  const statusRef = useRef<HTMLDivElement>(null);
  const [tier, setTier] = useState<StatusTier>(0);

  useLayoutEffect(() => {
    const element = statusRef.current;
    if (!element || typeof ResizeObserver === "undefined") {
      return;
    }
    const row = element.closest<HTMLElement>(
      '[data-testid="turn-actions-row"],[data-testid="session-bottom-bar"]',
    );
    const left = row?.querySelector<HTMLElement>('[data-testid$="-left"]') || null;
    const computed = getComputedStyle(element);
    const measureText = (text: string, horizontalPadding = 0) => {
      const probe = document.createElement("span");
      probe.textContent = text;
      probe.style.cssText = [
        "position:absolute",
        "left:-10000px",
        "top:0",
        "visibility:hidden",
        "white-space:nowrap",
        "pointer-events:none",
        `font-family:${computed.fontFamily}`,
        `font-size:${computed.fontSize}`,
        `font-style:${computed.fontStyle}`,
        `font-weight:${computed.fontWeight}`,
        `letter-spacing:${computed.letterSpacing}`,
        `padding:0 ${horizontalPadding}px`,
        `font-variant-numeric:${computed.fontVariantNumeric}`,
      ].join(";");
      element.appendChild(probe);
      const width = probe.getBoundingClientRect().width;
      probe.remove();
      return width;
    };
    const measure = () => {
      const rowWidth = row?.clientWidth || element.clientWidth;
      const leftWidth = left?.getBoundingClientRect().width || 0;
      const available = Math.max(0, rowWidth - leftWidth - STATUS_GAP - (statusNotice ? 24 + STATUS_GAP : 0));
      const model = 12 + (modelLabel ? STATUS_GAP + measureText(modelLabel) : 0);
      const contextFull = status.contextWindow
        ? measureText(formatContextWindowLabel(status.contextWindow, true) || "", 4)
        : fallbackInput ? measureText(fallbackInput, 4) : 0;
      const contextCounts = status.contextWindow
        ? measureText(formatContextWindowLabel(status.contextWindow, false) || "", 4)
        : fallbackInput ? measureText(fallbackInput, 4) : 0;
      const cacheFull = status.tokenUsage
        ? measureText(formatCacheHitLabel(status.tokenUsage, true) || "")
        : 0;
      const cacheIcon = status.tokenUsage
        ? measureText(formatCacheHitLabel(status.tokenUsage, false) || "")
        : 0;
      const next = chooseStatusTier(available, {
        model,
        contextFull,
        contextCounts,
        cacheFull,
        cacheIcon,
      }, rowWidth);
      setTier((previous) => (previous === next ? previous : next));
    };
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(element);
    if (row) observer.observe(row);
    if (left) observer.observe(left);
    return () => observer.disconnect();
  }, [modelLabel, status.contextWindow, status.tokenUsage, fallbackInput, statusNotice]);

  const showContext = (!!status.contextWindow || !!fallbackInput) && tier < 3;
  const showCache = cacheHitPercent(status.tokenUsage) !== null && tier < 4;
  return (
    <div
      ref={statusRef}
      data-testid="session-status-bar"
      data-tier={tier}
      style={{
        display: "flex",
        flexWrap: "nowrap",
        alignItems: "center",
        justifyContent: "flex-end",
        gap: "4px",
        minHeight: "16px",
        minWidth: 0,
        fontSize: "10px",
        lineHeight: "16px",
        color: "var(--text-secondary)",
        opacity: 0.7,
        fontVariantNumeric: "tabular-nums",
      }}
    >
      <span
        style={{
          display: "inline-flex",
          alignItems: "center",
          gap: "4px",
          minWidth: 0,
        }}
      >
        <AgentIcon
          key={status.agent}
          agentName={status.agent || ""}
          style={{ width: "12px", height: "12px", flexShrink: 0, color: themeColor }}
        />
        {modelLabel ? (
          <span
            data-testid="status-model"
            title={modelLabel}
            style={{
              minWidth: 0,
              display: "block",
              minHeight: "16px",
              lineHeight: "16px",
              whiteSpace: "nowrap",
              overflow: "hidden",
              textOverflow: "ellipsis",
            }}
          >
            {modelLabel}
          </span>
        ) : null}
      </span>
      {showContext ? (
        <span data-testid="status-context" style={{ display: "inline-flex", minWidth: 0 }}>
          {status.contextWindow ? <ContextWindowBadge contextWindow={status.contextWindow} showDetail={tier < 1} /> : <span style={{ whiteSpace: "nowrap" }}>{fallbackInput}</span>}
        </span>
      ) : null}
      {statusNotice ? (
        <>
          <button type="button" data-testid="status-uncertain" aria-label={statusNotice} title={statusNotice}
            popoverTarget={noticeId}
            style={{ display: "grid", placeItems: "center", width: 24, height: 24, padding: 0, border: 0,
              background: "transparent", flexShrink: 0, cursor: "pointer" }}>
            <span aria-hidden="true" style={{ width: 9, height: 9, borderRadius: "50%", background: "var(--status-warn)" }} />
          </button>
          <div id={noticeId} popover="auto" role="status"
            style={{ width: "min(300px, 85vw)", padding: "12px 16px", borderRadius: 10, border: "1px solid var(--border-color)",
              background: "var(--menu-solid-bg, var(--menu-bg))", color: "var(--text-primary)", lineHeight: 1.6,
              fontSize: 14, whiteSpace: "normal", overflowWrap: "anywhere" }}>
            {statusNotice}
          </div>
        </>
      ) : null}
      {showCache ? <CacheHitBadge usage={status.tokenUsage} showPercent={tier < 2} /> : null}
    </div>
  );
}
