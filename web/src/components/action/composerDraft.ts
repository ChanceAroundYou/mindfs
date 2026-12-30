import { currentUser } from "../../services/net/authGate";

const prefix = "mindfs.composerDraft.v1:";
const listeners = new Set<(key: string) => void>();
const memory = new Map<string, { text: string; version: string }>();
const failedWrites = new Map<string, string | null>();

export function composerDraftKey(scene: string, node: string, root: string, target: string): string {
  const user = currentUser();
  return prefix + JSON.stringify([user?.id || user?.username || "", scene, node, root, target]);
}
function readRecord(key: string): { text: string; version: string } {
  try {
    const raw = localStorage.getItem(key);
    if (failedWrites.has(key)) {
      if (failedWrites.get(key) === raw) return memory.get(key) || { text: "", version: "" };
      failedWrites.delete(key);
    }
    if (raw === null) return { text: "", version: "" };
    try {
      const record = JSON.parse(raw);
      if (record && typeof record.text === "string" && typeof record.version === "string") return record;
    } catch { /* legacy plain-text draft */ }
    return { text: raw, version: "" };
  } catch { return memory.get(key) || { text: "", version: "" }; }
}
export function readComposerDraft(key: string): string { return readRecord(key).text; }
export function writeComposerDraft(key: string, text: string): string {
  const version = `${Date.now()}-${Math.random().toString(36).slice(2)}`;
  const record = { text, version };
  memory.set(key, record);
  try {
    const previous = localStorage.getItem(key);
    try { localStorage.setItem(key, JSON.stringify(record)); failedWrites.delete(key); }
    catch { if (!failedWrites.has(key)) failedWrites.set(key, previous); }
  } catch { failedWrites.set(key, null); }
  listeners.forEach((listener) => listener(key));
  return version;
}
export function draftVersion(key: string): string { return readRecord(key).version; }
export function clearComposerDraft(key: string, version: string): boolean {
  if (draftVersion(key) !== version) return false;
  writeComposerDraft(key, "");
  return true;
}
export function subscribeComposerDraft(listener: (key: string) => void): () => void {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

export function draftWithTarget(key: string, target: string): string {
  try {
    const parts = JSON.parse(key.slice(prefix.length)) as string[];
    parts[4] = target;
    return prefix + JSON.stringify(parts);
  } catch { return key; }
}
export function moveComposerDraft(from: string, to: string): void {
  if (from === to) return;
  const text = readComposerDraft(from);
  if (!text) return;
  const existing = readComposerDraft(to);
  writeComposerDraft(to, existing && existing !== text ? `${existing}\n${text}` : text);
  writeComposerDraft(from, "");
}

const pendingVersions = new Map<string, string>();
export function claimDraft(key: string, version: string): boolean {
  if (pendingVersions.get(key) === version) return false;
  pendingVersions.set(key, version);
  return true;
}
export function releaseDraft(key: string, version: string): void {
  if (pendingVersions.get(key) === version) pendingVersions.delete(key);
}

// Remove submitted text from both the editor and remount storage before any
// async work. Only this exact empty revision may be rolled back on failure.
export function beginComposerSend(key: string, text: string) {
  const version = draftVersion(key);
  if (!claimDraft(key, version)) return;
  const emptyVersion = writeComposerDraft(key, "");
  let settled = false;
  return {
    version,
    settle(accepted: boolean | undefined) {
      if (settled) return false;
      settled = true;
      releaseDraft(key, version);
      if (accepted === false && text && draftVersion(key) === emptyVersion) writeComposerDraft(key, text);
      return true;
    },
  };
}
