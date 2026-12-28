/**
 * 流活动时钟：记录每个会话 pending 键最近一次收到**活事件**的时间。
 *
 * 为什么需要它：5s 旁路轮询把 `/api/replying-sessions` 当「在回复中」的权威真相，
 * 但服务端的 pending 表并不总是跟得上流——回合边界过后后台任务 / 自主循环仍在吐流时，
 * 事件条目会以空身份惰性重建（见 stream_hub_replay.go 的 AppendReplyEvent），
 * 列表里看不到它。客户端这边活事件明明还在到，轮询却每 5s 判一次「刚完成」→
 * 重锚 → ready → 重放，状态条随事件与轮询来回跳。
 *
 * 止血口径：**最近 TTL 内收到过活事件的键，轮询不得把它清成完成**。事件停了，
 * TTL 过期后的第一轮轮询照常收尾（完成音、未读、重锚都还在）。这是对服务端状态
 * 不一致的兜底；根因修复是让服务端把仍在出流的会话报成回复中，两条一起用。
 *
 * 只认「活事件」：重放快照（reset 批帧）由 sessionDispatcher 打 `_replay`，不进来。
 */
export const STREAM_ACTIVITY_TTL_MS = 15_000;

const lastActivityAt = new Map<string, number>();
const activityState = new Map<string, { revision: number; pending: boolean }>();
let activityRevision = 0;

export function currentActivityRevision() { return activityRevision; }

export function sessionActivity(key: string) {
  return activityState.get(key);
}

function recordActivity(key: string, pending: boolean) {
  activityState.delete(key);
  activityState.set(key, { revision: ++activityRevision, pending });
  if (activityState.size > 4096) activityState.delete(activityState.keys().next().value!);
}

export function noteSessionCompletion(key: string): void {
  recordActivity(key, false);
}


/** 记一次活事件。`key` 必须与 pending 表同口径（nodeId::rootId::sessionKey）。 */
export function noteStreamActivity(key: string, now = Date.now()): void {
  const k = String(key || "");
  if (!k) return;
  lastActivityAt.set(k, now);
  recordActivity(k, true);
}

/** 该键是否在 `ttl` 内有过活事件。 */
export function streamActiveRecently(
  key: string,
  now = Date.now(),
  ttl = STREAM_ACTIVITY_TTL_MS,
): boolean {
  const at = lastActivityAt.get(String(key || ""));
  if (typeof at !== "number") return false;
  return now - at < ttl;
}

/**
 * 清掉过期条目，避免键随会话数量无界增长。
 *
 * 只在轮询里调（5s 一次）而不是每条事件都扫：message_chunk 能到 ~100/s，
 * 在热路径上遍历整张表不值得。
 */
export function pruneStreamActivity(now = Date.now()): void {
  for (const [key, at] of lastActivityAt) {
    if (now - at >= STREAM_ACTIVITY_TTL_MS) lastActivityAt.delete(key);
  }
}

/** 测试用：清空模块级状态。 */
export function resetStreamActivityForTests(): void {
  lastActivityAt.clear();
  activityState.clear();
}