import { useSyncExternalStore } from "react";
import { scopeSessionKey, sessionKeyNodeId } from "./scope";

export type SessionActivity = { kind: "thinking" | "generating" | "tool" | "subagent" | "subagent_dispatched" | "scheduled_wait" | "waiting"; wake_at_ms?: number; subagent_dispatched?: boolean };
type Stamp = { epoch?: unknown; revision?: unknown };
const values = new Map<string, SessionActivity>();
const stamps = new Map<string, { epoch: string; revision: number }>();
const retiredEpochs = new Map<string, Set<string>>();
const activityGenerations = new Map<string, number>();
const nodeEpochs = new Map<string, string>();
const retiredNodeEpochs = new Map<string, Set<string>>();
let accountGeneration = 0;
export const BACKGROUND_ACTIVITY_TTL_MS = 90_000;
const backgroundUntil = new Map<string, number>();
const backgroundObserved = new Map<string, string>();
let expiryTimer: ReturnType<typeof setTimeout> | undefined;
function scheduleExpiry() {
  if (expiryTimer) clearTimeout(expiryTimer);
  const next = Math.min(...backgroundUntil.values());
  if (!Number.isFinite(next)) { expiryTimer = undefined; return; }
  expiryTimer = setTimeout(() => {
    const now = Date.now();
    for (const [key, until] of backgroundUntil) if (until <= now) backgroundUntil.delete(key);
    emit();
    scheduleExpiry();
  }, Math.max(0, next - Date.now()));
}
export function noteBackgroundActivity(key: string, updatedAt?: unknown) {
  const token = typeof updatedAt === "string" ? updatedAt : "";
  if (token && backgroundObserved.get(key) === token) return;
  if (token) backgroundObserved.set(key, token);
  const wasActive = hasBackgroundActivity(key);
  const eventTime = token ? Date.parse(token) : NaN;
  const age = Number.isFinite(eventTime) ? Date.now() - eventTime : 0;
  // Large clock skew makes absolute age unreliable; still never renew an unchanged timestamp.
  const remaining = age >= 0 && age <= 300_000 ? Math.max(0, BACKGROUND_ACTIVITY_TTL_MS - age) : BACKGROUND_ACTIVITY_TTL_MS;
  if (!remaining) { clearBackgroundActivity(key, false); return; }
  backgroundUntil.set(key, Date.now() + remaining);
  scheduleExpiry();
  if (!wasActive) emit();
}
export function clearBackgroundActivity(key: string, forgetObservation = true) {
  if (forgetObservation) backgroundObserved.delete(key);
  if (backgroundUntil.delete(key)) { scheduleExpiry(); emit(); }
}

export function clearAllSessionActivities() {
  accountGeneration++;
  values.clear(); stamps.clear(); retiredEpochs.clear(); activityGenerations.clear();
  nodeEpochs.clear(); retiredNodeEpochs.clear(); backgroundUntil.clear(); backgroundObserved.clear();
  scheduleExpiry();
  emit();
}
if (typeof window !== "undefined") window.addEventListener("mindfs:logout", clearAllSessionActivities);

function changeNodeEpoch(node: string, epoch: string): boolean {
  if (retiredNodeEpochs.get(node)?.has(epoch)) return false;
  const old = nodeEpochs.get(node);
  if (old && old !== epoch) {
    const retired = retiredNodeEpochs.get(node) || new Set<string>();
    retired.add(old); retiredNodeEpochs.set(node, retired);
    for (const key of new Set([...values.keys(), ...stamps.keys(), ...backgroundUntil.keys(), ...backgroundObserved.keys()])) {
      if (sessionKeyNodeId(key) !== node) continue;
      values.delete(key); stamps.delete(key); retiredEpochs.delete(key);
      backgroundUntil.delete(key); backgroundObserved.delete(key);
    }
    scheduleExpiry(); emit();
  }
  nodeEpochs.set(node, epoch);
  return true;
}
export function hasBackgroundActivity(key: string) {
  return (backgroundUntil.get(key) || 0) > Date.now();
}
export function useBackgroundActivity(key: string): boolean {
  return useSyncExternalStore(
    fn => { listeners.add(fn); return () => { listeners.delete(fn); }; },
    () => hasBackgroundActivity(key), () => false,
  );
}
const listeners = new Set<() => void>();
const emit = () => listeners.forEach(fn => fn());

export function parseSessionActivity(value: unknown): SessionActivity | undefined {
  if (!value || typeof value !== "object") return undefined;
  const v = value as Record<string, unknown>;
  if (!["thinking", "generating", "tool", "subagent", "subagent_dispatched", "scheduled_wait", "waiting"].includes(String(v.kind))) return undefined;
  const wake = v.wake_at_ms;
  return { kind: v.kind as SessionActivity["kind"], ...(typeof wake === "number" && Number.isSafeInteger(wake) && wake > 0 ? { wake_at_ms: wake } : {}), ...(v.subagent_dispatched === true ? { subagent_dispatched: true } : {}) };
}

function acceptStamp(key: string, stamp: Stamp, live: boolean) {
  const oldStamp = stamps.get(key);
  if (typeof stamp.epoch === "string" && typeof stamp.revision === "number" && Number.isSafeInteger(stamp.revision)) {
    if (!changeNodeEpoch(sessionKeyNodeId(key), stamp.epoch)) return false;
    if (retiredEpochs.get(key)?.has(stamp.epoch)) return false;
    if (oldStamp?.epoch === stamp.epoch && oldStamp.revision > stamp.revision) return false;
    if (oldStamp && oldStamp.epoch !== stamp.epoch) {
      const retired = retiredEpochs.get(key) || new Set<string>();
      retired.add(oldStamp.epoch);
      retiredEpochs.set(key, retired);
    }
    stamps.set(key, { epoch: stamp.epoch, revision: stamp.revision });
  }
  if (live) activityGenerations.set(key, (activityGenerations.get(key) || 0) + 1);
  return true;
}

export function noteBackgroundStream(key: string, stamp: Stamp, terminal = false) {
  if (!acceptStamp(key, stamp, true)) return;
  if (terminal) clearBackgroundActivity(key); else noteBackgroundActivity(key);
}

export function setSessionActivity(key: string, value: unknown, stamp: Stamp = {}, live = false) {
  if (!acceptStamp(key, stamp, live)) return false;
  const next = parseSessionActivity(value);
  const old = values.get(key);
  if (old?.kind === next?.kind && old?.wake_at_ms === next?.wake_at_ms && old?.subagent_dispatched === next?.subagent_dispatched) return true;
  if (next) values.set(key, next); else values.delete(key);
  emit();
  return true;
}

export function beginActivitySnapshot() {
  const generations = new Map(activityGenerations);
  const account = accountGeneration;
  return (key: string, stamp: Stamp = {}) => {
    if (account !== accountGeneration) return false;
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
    if (accept(key, stamp)) {
      if (setSessionActivity(key, !row.background && (row.active || row.status === "replying") ? row.activity : undefined, stamp)) {
        if (row.background === true) noteBackgroundActivity(key, row.updatedAt || row.updated_at);
        else clearBackgroundActivity(key);
      }
    }
  }
  for (const key of new Set([...values.keys(), ...backgroundUntil.keys(), ...backgroundObserved.keys()])) {
    if (sessionKeyNodeId(key) === node && !seen.has(key) && accept(key, stamp) && setSessionActivity(key, undefined, stamp)) clearBackgroundActivity(key);
  }
}

export function getSessionActivity(key: string) { return values.get(key); }

export function useSessionActivity(key: string): SessionActivity | undefined {
  return useSyncExternalStore(
    fn => { listeners.add(fn); return () => { listeners.delete(fn); }; },
    () => values.get(key),
    () => undefined,
  );
}
