import React from "react";
import type { TokenUsage } from "../../shared/sessionTypes";
import { formatCompactTokenCount, formatContextWindowPercent } from "./sessionViewerFormat";

/**
 * 缓存命中率徽标（常驻状态条用）。
 *
 * 只显示 harness **确实上报** 的缓存读字段；没有 `cacheReadTokens` 时返回 null，
 * 由状态条隐藏该项 —— 不能把「未上报」画成 0%。
 */
export function cacheHitPercent(usage?: TokenUsage): number | null {
  if (!usage || !Number.isFinite(usage.cacheReadTokens)) {
    return null;
  }
  const inputTokens = Math.max(0, Number(usage.inputTokens || 0));
  if (inputTokens <= 0) {
    return null;
  }
  const cacheReadTokens = Math.max(0, Number(usage.cacheReadTokens || 0));
  return Math.round(Math.min(1, cacheReadTokens / inputTokens) * 100);
}

/** 状态条展示的缓存文案；showPercent=false 时只留图标，供窄宽度降级使用。 */
export function formatCacheHitLabel(usage?: TokenUsage, showPercent = true): string | null {
  const percent = cacheHitPercent(usage);
  return percent === null ? null : showPercent ? `♻ ${percent}%` : "♻";
}

export function CacheHitBadge({
  usage,
  showPercent = true,
}: {
  usage?: TokenUsage;
  showPercent?: boolean;
}) {
  const label = formatCacheHitLabel(usage, showPercent);
  if (label === null || !usage) {
    return null;
  }
  const inputTokens = Math.max(0, Number(usage.inputTokens || 0));
  const cacheReadTokens = Math.max(0, Number(usage.cacheReadTokens || 0));
  return (
    <span
      data-testid="status-cache"
      title={`♻ ${formatCompactTokenCount(cacheReadTokens)}/${formatCompactTokenCount(inputTokens)} cached`}
      style={{
        display: "inline-flex",
        alignItems: "center",
        minHeight: "16px",
        lineHeight: "16px",
        whiteSpace: "nowrap",
        fontVariantNumeric: "tabular-nums",
      }}
    >
      {label}
    </span>
  );
}

/** 上下文文案；showDetail=false 时隐藏百分比、只留 `161/200K` 用量（无括号），供窄宽度降级。 */
export function formatContextWindowLabel(
  contextWindow?: { totalTokens: number; modelContextWindow: number },
  showDetail = true,
): string | null {
  const metrics = formatContextWindowPercent(contextWindow);
  if (!contextWindow || !metrics) {
    return null;
  }
  // 同一行只标一次单位。小于 1K 的非零用量不能写成 0，也不能混用个数和千数。
  const limit = contextWindow.modelContextWindow;
  const thousands = limit >= 1000;
  const used = !thousands ? metrics.usedTokens : metrics.usedTokens < 1000
    ? "<1" : Math.round(metrics.usedTokens / 1000);
  const total = thousands ? `${Math.round(limit / 1000)}K` : limit;
  // 窄屏先隐藏百分比、保留用量计数（且去掉括号）：用户看的是「用了多少 / 上限」，
  // 百分比是它的派生值。反过来的顺序（先丢明细只留 46%）会被要求改正。
  if (!showDetail) {
    return `${used}/${total}`;
  }
  return `${metrics.percent}%(${used}/${total})`;
}

export function ContextWindowBadge({
  contextWindow,
  showDetail = true,
}: {
  contextWindow?: { totalTokens: number; modelContextWindow: number };
  showDetail?: boolean;
}) {
  const metrics = formatContextWindowPercent(contextWindow);
  const label = formatContextWindowLabel(contextWindow, showDetail);
  if (!metrics || label === null) {
    return null;
  }
  const hue =
    metrics.percent >= 90
      ? "#dc2626"
      : metrics.percent >= 75
        ? "#ea580c"
        : "#0f766e";
  return (
    <span
      title={`Context Window ${metrics.percent}% used (${metrics.usedTokens}/${contextWindow?.modelContextWindow} used)`}
      style={{
        display: "inline-flex",
        alignItems: "center",
        justifyContent: "center",
        flexWrap: "nowrap",
        minWidth: 0,
        color: hue,
        fontSize: "10px",
        lineHeight: "16px",
        minHeight: "16px",
        // 行骨架已有 4px gap；这里只补 2px，文字间可见空隙 6px，不再像 6px 内边距时撑到 10px。
        padding: "0 2px",
        fontVariantNumeric: "tabular-nums",
        whiteSpace: "nowrap",
      }}
    >
      {label}
    </span>
  );
}
