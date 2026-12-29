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

// 容量以十进制 M 展示，1,048,576 也读作 1M。恰好在半档时保留较小值。
function contextAmount(tokens: number): string {
  if (tokens < 1_000) return "<1K";
  if (tokens < 999_500) return `${Math.round(tokens / 1000)}K`;
  return `${Math.ceil((tokens - 50_000) / 100_000) / 10}M`;
}

/** 窄屏只保留用量与上限，精确计数仍用于百分比和提示。 */
export function formatContextWindowLabel(
  contextWindow?: { totalTokens: number; modelContextWindow: number },
  showDetail = true,
): string | null {
  const metrics = formatContextWindowPercent(contextWindow);
  if (!contextWindow || !metrics) {
    return null;
  }
  const limit = contextWindow.modelContextWindow;
  const format = limit < 1000 ? String : contextAmount;
  const total = format(limit);
  const used = format(metrics.usedTokens);
  // K 上限共用尾部单位；M 上限保留用量自身的单位，避免把 200K 读成 200M。
  const counts = `${total.endsWith("K") ? used.replace(/K$/, "") : used}/${total}`;
  return showDetail ? `${metrics.percent}%(${counts})` : counts;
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
        : "var(--ink-teal)";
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
