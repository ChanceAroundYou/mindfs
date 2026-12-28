import { useSyncExternalStore } from "react";
import { scopeSessionKey, sessionKeyNodeId } from "./scope";

export type SessionActivity = { kind: "thinking" | "generating" | "tool" | "subagent" | "scheduled_wait" | "waiting"; wake_at_ms?: number };
type Stamp = { epoch?: unknown; revision?: unknown };
const values = new Map<string, SessionActivity>();
const stamps = new Map<string, { epoch: string; revision: number }>();
const retiredEpochs = new Map<string, Set<string>>();
const activityGenerations = new Map<string, number>();
const listeners = new Set<() => void>();
const emit = () => listeners.forEach(fn => fn());

export function parseSessionActivity(value: unknown): SessionActivity | undefined {
  if (!value || typeof value !== "object") return undefined;
  const v = value as Record<string, unknown>;
  if (!["thinking", "generating", "tool", "subagent", "scheduled_wait", "waiting"].includes(String(v.kind))) return undefined;
  const wake = v.wake_at_ms;
  return { kind: v.kind as SessionActivity["kind"], ...(typeof wake === "number" && Number.isSafeInteger(wake) && wake > 0 ? { wake_at_ms: wake } : {}) };
}

export function setSessionActivity(key: string, value: unknown, stamp: Stamp = {}, live = false) {
  if (live) activityGenerations.set(key, (activityGenerations.get(key) || 0) + 1);
  const oldStamp = stamps.get(key);
  if (typeof stamp.epoch === "string" && typeof stamp.revision === "number" && Number.isSafeInteger(stamp.revision)) {
    if (retiredEpochs.get(key)?.has(stamp.epoch)) return;
    if (oldStamp?.epoch === stamp.epoch && oldStamp.revision > stamp.revision) return;
    if (oldStamp && oldStamp.epoch !== stamp.epoch) {
      const retired = retiredEpochs.get(key) || new Set<string>();
      retired.add(oldStamp.epoch);
      retiredEpochs.set(key, retired);
    }
    stamps.set(key, { epoch: stamp.epoch, revision: stamp.revision });
  }
  const next = parseSessionActivity(value);
  const old = values.get(key);
  if (old?.kind === next?.kind && old?.wake_at_ms === next?.wake_at_ms) return;
  if (next) values.set(key, next); else values.delete(key);
  emit();
}

export function beginActivitySnapshot() {
  const generations = new Map(activityGenerations);
  return (key: string, stamp: Stamp = {}) => {
    if ((generations.get(key) || 0) === (activityGenerations.get(key) || 0)) return true;
    const current = stamps.get(key);
    return !!current && current.epoch === stamp.epoch && typeof stamp.revision === "number" && stamp.revision > current.revision;
  };
}

/** Only an accepted node snapshot may replace that node's activity. */
export function setNodeSessionActivities(node: string, rows: any[], stamp: Stamp, accept = (_key: string, _stamp: Stamp) => true) {
  const seen = new Set<string>();
  for (const row of rows) {
    const root = String(row?.rootId || row?.root_id || "");
    const session = String(row?.sessionKey || row?.session_key || "");
    if (!root || !session) continue;
    const key = scopeSessionKey(node, root, session);
    seen.add(key);
    if (accept(key, stamp)) setSessionActivity(key, !row.background && (row.active || row.status === "replying") ? row.activity : undefined, stamp);
  }
  for (const key of values.keys()) if (sessionKeyNodeId(key) === node && !seen.has(key) && accept(key, stamp)) setSessionActivity(key, undefined, stamp);
}

export function getSessionActivity(key: string) { return values.get(key); }

export function useSessionActivity(key: string): SessionActivity | undefined {
  return useSyncExternalStore(
    fn => { listeners.add(fn); return () => { listeners.delete(fn); }; },
    () => values.get(key),
    () => undefined,
  );
}
