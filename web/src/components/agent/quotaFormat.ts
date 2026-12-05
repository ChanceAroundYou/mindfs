/**
 * Shared formatting for account quota chips (Codex rate limits and the
 * Antigravity `/quota` windows). Both agents expose the same shape: a used
 * percentage plus an optional reset timestamp.
 */
export type QuotaWindowLike = {
  used_percent: number;
  resets_at?: number;
};

/** 剩余百分比；无效数据返回 null，胶囊据此决定是否渲染。 */
export function remainingPercent(window?: QuotaWindowLike): number | null {
  const used = window?.used_percent;
  if (typeof used !== "number" || !Number.isFinite(used)) return null;
  return Math.max(0, Math.min(100, Math.round(100 - used)));
}

export function formatClockTime(unixSeconds: number): string {
  return new Intl.DateTimeFormat(undefined, { hour: "2-digit", minute: "2-digit" }).format(new Date(unixSeconds * 1000));
}

/** 距离重置还剩多少天多少小时。胶囊里的周限文案沿用这个粗粒度，保持不变。 */
export function formatRemaining(resetsAt: number, nowMs: number): { days: number; hours: number } {
  const ms = Math.max(0, resetsAt * 1000 - nowMs);
  return {
    days: Math.floor(ms / 86_400_000),
    hours: Math.floor((ms % 86_400_000) / 3_600_000),
  };
}

/** 详情里的倒计时精确到分钟：胶囊只写「4d 21h」，详情写「4d 21h 7m」。 */
export function formatRemainingDetailed(resetsAt: number, nowMs: number): { days: number; hours: number; minutes: number } {
  const totalMinutes = Math.max(0, Math.ceil((resetsAt * 1000 - nowMs) / 60_000));
  return {
    days: Math.floor(totalMinutes / 1440),
    hours: Math.floor((totalMinutes % 1440) / 60),
    minutes: totalMinutes % 60,
  };
}

/** 详情里的精确重置时刻：当天只写 HH:MM，跨天补上日期，保证「精确到分钟」又不丢日。 */
export function formatResetMoment(resetsAt: number, nowMs: number): string {
  const target = new Date(resetsAt * 1000);
  const now = new Date(nowMs);
  const sameDay =
    target.getFullYear() === now.getFullYear() &&
    target.getMonth() === now.getMonth() &&
    target.getDate() === now.getDate();
  if (sameDay) return formatClockTime(resetsAt);
  return new Intl.DateTimeFormat(undefined, {
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
  }).format(target);
}