import type { SessionBlock } from "../../shared/sessionTypes";

export type ConfirmedSteer = { rootId: string; sessionKey: string; nodeId?: string; queueId: string; userSeq: number; mindfsId: string; content: string };
const listeners = new Set<(event: ConfirmedSteer) => void>();
export function notifyConfirmedSteer(event: ConfirmedSteer) { listeners.forEach(listener => listener(event)); }
export function subscribeConfirmedSteer(listener: (event: ConfirmedSteer) => void) {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

/** Merge by server identity; a replayed persisted block already carries the same queue id. */
export function mergeConfirmedSteer(blocks: Record<string, SessionBlock[]>, exchanges: ReadonlyArray<{ seq?: number; role?: string; mindfs_id?: string; content?: string }>, event: ConfirmedSteer): Record<string, SessionBlock[]> {
  const user = exchanges.find(row => row.seq === event.userSeq && row.role === "user" && row.mindfs_id === event.mindfsId);
  if (!user) return blocks;
  const key = String(event.userSeq);
  const existing = blocks[key] || (user.content ? [{ seq: event.userSeq, pos: 0, type: "text", text: user.content }] : []);
  if (existing.some(block => block.steer_queue_id === event.queueId)) return blocks;
  const pos = existing.reduce((max, block) => Math.max(max, block.pos), -1) + 1;
  return { ...blocks, [key]: [...existing, { seq: event.userSeq, pos, type: "text", text: `\n\n${event.content}`, mindfs_id: event.mindfsId, steer_queue_id: event.queueId }] };
}

type SettledSteer = { rootId: string; sessionKey: string; nodeId?: string; queueId: string };
const settledListeners = new Set<(event: SettledSteer) => void>();
export function notifySettledSteer(event: SettledSteer) { settledListeners.forEach(listener => listener(event)); }
export function subscribeSettledSteer(listener: (event: SettledSteer) => void) {
  settledListeners.add(listener);
  return () => { settledListeners.delete(listener); };
}
