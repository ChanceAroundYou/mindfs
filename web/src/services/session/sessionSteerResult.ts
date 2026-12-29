import type { SteerStatus } from "../../shared/sessionTypes";
import { currentUser } from "../net/authGate";
import type { SessionBlock } from "../../shared/sessionTypes";

export type ConfirmedSteer = { rootId: string; sessionKey: string; nodeId?: string; queueId: string; userSeq: number; mindfsId: string; content: string; anchorTool?: string; anchorKind?: "assistant_text" | "thought"; anchorOffset?: number; timestamp?: string; status?: SteerStatus };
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
  return { ...blocks, [key]: [...existing, { seq: event.userSeq, pos, type: "steer", text: event.content, mindfs_id: event.mindfsId, steer_queue_id: event.queueId, steer_anchor_tool: event.anchorTool, steer_anchor_kind: event.anchorKind, steer_anchor_offset: event.anchorOffset, steer_timestamp: event.timestamp, steer_status: event.status || "confirmed" }] };
}

type SettledSteer = { rootId: string; sessionKey: string; nodeId?: string; queueId: string };
const settledListeners = new Set<(event: SettledSteer) => void>();
export function notifySettledSteer(event: SettledSteer) { settledListeners.forEach(listener => listener(event)); }
export function subscribeSettledSteer(listener: (event: SettledSteer) => void) {
  settledListeners.add(listener);
  return () => { settledListeners.delete(listener); };
}

type SteerRow = { seq?: number; role?: string; mindfs_id?: string; content?: string };

/** Server revisions win, except confirmed append-only blocks on the same persistent user row. */
export function mergeSteerHistory(
  incoming: Record<string, SessionBlock[]>, rows: ReadonlyArray<SteerRow>,
  previous: Record<string, SessionBlock[]>, previousRows: ReadonlyArray<SteerRow>,
  confirmations: ReadonlyArray<ConfirmedSteer> = [],
): Record<string, SessionBlock[]> {
  let result = incoming;
  const priorUsers = new Set(previousRows.filter(row => row.role === "user" && row.seq && row.mindfs_id).map(row => JSON.stringify([row.seq, row.mindfs_id])));
  for (const row of rows) {
    if (!row.seq || row.role !== "user" || !row.mindfs_id) continue;
    if (!priorUsers.has(JSON.stringify([row.seq, row.mindfs_id]))) continue;
    for (const block of previous[String(row.seq)] || []) {
      if (!block.steer_queue_id || block.mindfs_id !== row.mindfs_id) continue;
      const key = String(row.seq);
      const existing = result[key] || (row.content ? [{ seq: row.seq, pos: 0, type: "text", text: row.content }] : []);
      if (existing.some(item => item.steer_queue_id === block.steer_queue_id)) continue;
      const pos = existing.reduce((max, item) => Math.max(max, item.pos), -1) + 1;
      result = { ...result, [key]: [...existing, { ...block, pos }] };
    }
  }
  for (const event of confirmations) result = mergeConfirmedSteer(result, rows, event);
  return result;
}

/** Pending confirmations are partitioned by the caller's account/node/session scope. */
export function createSteerConfirmationStore() {
  const scopes = new Map<string, Map<string, ConfirmedSteer>>();
  return {
    add(scope: string, event: ConfirmedSteer) {
      let entries = scopes.get(scope);
      if (!entries) scopes.set(scope, entries = new Map());
      entries.set(JSON.stringify([event.userSeq, event.mindfsId, event.queueId]), event);
      if (entries.size > 1024) entries.delete(entries.keys().next().value!);
      if (scopes.size > 128) scopes.delete(scopes.keys().next().value!);
    },
    get(scope: string) { return [...(scopes.get(scope)?.values() || [])]; },
    clear(scope: string) { scopes.delete(scope); },
    clearAll() { scopes.clear(); },
  };
}
export const appSteerConfirmations = createSteerConfirmationStore();
if (typeof window !== "undefined") window.addEventListener("mindfs:logout", () => appSteerConfirmations.clearAll());

export function appSteerScope(cacheKey: string) { return JSON.stringify([currentUser()?.id || currentUser()?.username || "", cacheKey]); }
export function getAppSteerConfirmations(cacheKey: string) { return appSteerConfirmations.get(appSteerScope(cacheKey)); }

/** Preserve older pages without carrying blocks across a replaced row identity. */
export function combineWindowBlocks(previous: Record<string, SessionBlock[]>, incoming: Record<string, SessionBlock[]>, rows: ReadonlyArray<SteerRow>) {
  const result = { ...previous };
  for (const row of rows) if (row.seq) delete result[String(row.seq)];
  return { ...result, ...incoming };
}
