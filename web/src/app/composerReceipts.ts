import { currentUser } from "../services/net/authGate";
import { clearComposerDraft, draftWithTarget, moveComposerDraft, releaseDraft } from "../components/action/composerDraft";

export type ReceiptCallback = ((sessionKey: string, tempKey: string, accepted: boolean) => void) & {
  draftKey?: string;
  draftVersion?: string;
  onExpire?: () => void;
};
type Receipt = { draftKey: string; draftVersion: string; tempKey: string; expires: number };
const lifetime = 24 * 60 * 60 * 1000;
const callbacks = new Map<string, { callback: ReceiptCallback; timer: ReturnType<typeof setTimeout> }>();
const fallback = new Map<string, Record<string, Receipt>>();
const dirty = new Map<string, string | null>();

function accountKey(): string {
  const user = currentUser();
  return `mindfs.composerReceipts.v1:${JSON.stringify(user?.id || user?.username || "")}`;
}
function load(key: string): Record<string, Receipt> {
  try {
    const raw = localStorage.getItem(key);
    if (dirty.has(key)) {
      if (dirty.get(key) === raw) return { ...(fallback.get(key) || {}) };
      dirty.delete(key);
    }
    const parsed = raw ? JSON.parse(raw) : {};
    return parsed && typeof parsed === "object" && !Array.isArray(parsed) ? parsed : {};
  } catch { return { ...(fallback.get(key) || {}) }; }
}
function save(key: string, entries: Record<string, Receipt>): void {
  fallback.set(key, { ...entries });
  try {
    const old = localStorage.getItem(key);
    try { localStorage.setItem(key, JSON.stringify(entries)); dirty.delete(key); }
    catch { if (!dirty.has(key)) dirty.set(key, old); }
  } catch { dirty.set(key, null); }
}
function prune(entries: Record<string, Receipt>): boolean {
  let changed = false;
  for (const [id, entry] of Object.entries(entries)) {
    if (!entry || typeof entry.draftKey !== "string" || typeof entry.draftVersion !== "string" || typeof entry.tempKey !== "string" || typeof entry.expires !== "number" || entry.expires <= Date.now()) { delete entries[id]; changed = true; }
  }
  return changed;
}
function callbackKey(account: string, id: string): string { return `${account}:${id}`; }

/** Records only metadata; replay remains the responsibility of the existing recovery path. */
export function watchComposerReceipt(id: string, callback: ReceiptCallback, tempKey = ""): void {
  const account = accountKey(), key = callbackKey(account, id);
  const previous = callbacks.get(key);
  if (previous) clearTimeout(previous.timer);
  const timer = setTimeout(() => {
    callbacks.delete(key);
    // A missing receipt says nothing about delivery. Only a rejection should restore sent text.
    if (callback.onExpire) callback.onExpire();
    else callback("", "", false);
    const entries = load(account);
    if (entries[id]?.expires <= Date.now()) { delete entries[id]; save(account, entries); }
  }, lifetime);
  callbacks.set(key, { callback, timer });
  const entries = load(account);
  prune(entries);
  if (callback.draftKey && callback.draftVersion !== undefined) {
    entries[id] = { draftKey: callback.draftKey, draftVersion: callback.draftVersion, tempKey, expires: Date.now() + lifetime };
  }
  save(account, entries);
}
function settle(id: string, sessionKey: string, tempKey: string, accepted: boolean): void {
  const account = accountKey(), key = callbackKey(account, id);
  const entries = load(account);
  prune(entries);
  const entry = entries[id];
  delete entries[id];
  save(account, entries);
  const pending = callbacks.get(key);
  if (pending) {
    clearTimeout(pending.timer);
    callbacks.delete(key);
    pending.callback(sessionKey, tempKey || entry?.tempKey || "", accepted);
  } else if (entry) {
    releaseDraft(entry.draftKey, entry.draftVersion);
    if (accepted) {
      const temporary = tempKey || entry.tempKey;
      if (temporary && sessionKey) moveComposerDraft(draftWithTarget(entry.draftKey, temporary), draftWithTarget(entry.draftKey, sessionKey));
      clearComposerDraft(entry.draftKey, entry.draftVersion);
    }
  }
}
export function acceptComposerReceipt(id: string, sessionKey: string, tempKey: string): void { settle(id, sessionKey, tempKey, true); }
export function rejectComposerReceipt(id: string): void { settle(id, "", "", false); }
