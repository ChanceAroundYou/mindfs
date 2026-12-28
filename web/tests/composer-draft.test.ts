import { beforeEach, describe, expect, it, vi } from "vitest";

let user = { id: "u1", username: "alice", role: "user" };
vi.mock("../src/services/net/authGate", () => ({ currentUser: () => user }));
import { claimDraft, clearComposerDraft, composerDraftKey, draftVersion, draftWithTarget, moveComposerDraft, readComposerDraft, releaseDraft, writeComposerDraft } from "../src/components/action/composerDraft";
import { acceptComposerReceipt, rejectComposerReceipt, watchComposerReceipt } from "../src/app/composerReceipts";

beforeEach(() => {
  const data = new Map<string, string>();
  vi.stubGlobal("localStorage", { getItem: (key: string) => data.get(key) ?? null, setItem: (key: string, value: string) => data.set(key, value), removeItem: (key: string) => data.delete(key) });
  user = { id: "u1", username: "alice", role: "user" };
});

describe("composer drafts", () => {
  it("partitions account, node, project, target and scene", () => {
    const key = composerDraftKey("session", "n1", "p", "s");
    writeComposerDraft(key, "draft");
    for (const other of [composerDraftKey("session", "n2", "p", "s"), composerDraftKey("session", "n1", "q", "s"), composerDraftKey("session", "n1", "p", "new"), composerDraftKey("task", "n1", "p", "s")]) expect(readComposerDraft(other)).toBe("");
    user = { id: "u2", username: "bob", role: "user" };
    expect(readComposerDraft(composerDraftKey("session", "n1", "p", "s"))).toBe("");
    expect(readComposerDraft(key)).toBe("draft");
  });
  it("keeps later edits when an earlier request is accepted", () => {
    const key = composerDraftKey("session", "n", "p", "late");
    const sent = writeComposerDraft(key, "before");
    writeComposerDraft(key, "after");
    expect(clearComposerDraft(key, sent)).toBe(false);
    expect(readComposerDraft(key)).toBe("after");
    expect(clearComposerDraft(key, draftVersion(key))).toBe(true);
  });
  it("protects another tab's edit from an earlier receipt", () => {
    const key = composerDraftKey("session", "n", "p", "tab");
    const sent = writeComposerDraft(key, "before");
    localStorage.setItem(key, JSON.stringify({ text: "other tab", version: "other-tab-version" }));
    expect(clearComposerDraft(key, sent)).toBe(false);
    expect(readComposerDraft(key)).toBe("other tab");
  });
  it("moves temporary session edits and blocks repeated submission of a version", () => {
    const base = composerDraftKey("session", "n", "p", "new");
    const temp = draftWithTarget(base, "tmp");
    const real = draftWithTarget(base, "real");
    writeComposerDraft(temp, "edit");
    moveComposerDraft(temp, real);
    expect(readComposerDraft(real)).toBe("edit");
    expect(readComposerDraft(temp)).toBe("");
    writeComposerDraft(temp, "edit");
    moveComposerDraft(temp, real);
    expect(readComposerDraft(real)).toBe("edit");
    const version = draftVersion(real);
    expect(claimDraft(real, version)).toBe(true);
    expect(claimDraft(real, version)).toBe(false);
    releaseDraft(real, version);
    expect(claimDraft(real, version)).toBe(true);
    releaseDraft(real, version);
  });
  it("resolves only the matching request and reports rejection", () => {
    const first = vi.fn(), second = vi.fn();
    watchComposerReceipt("first", first); watchComposerReceipt("second", second);
    acceptComposerReceipt("first", "real", "tmp");
    expect(first).toHaveBeenCalledWith("real", "tmp", true);
    expect(second).not.toHaveBeenCalled();
    rejectComposerReceipt("second");
    expect(second).toHaveBeenCalledWith("", "", false);
  });
});

it("settles persisted receipt after module reload only for its original account and version", async () => {
  const key = composerDraftKey("session", "n", "p", "reload");
  const version = writeComposerDraft(key, "sent");
  const callback = Object.assign(vi.fn(), { draftKey: key, draftVersion: version });
  watchComposerReceipt("reload-request", callback, "tmp");
  vi.resetModules();
  const reloaded = await import("../src/app/composerReceipts");
  user = { id: "u2", username: "bob", role: "user" };
  reloaded.acceptComposerReceipt("reload-request", "real", "");
  expect(readComposerDraft(key)).toBe("sent");
  user = { id: "u1", username: "alice", role: "user" };
  reloaded.acceptComposerReceipt("reload-request", "real", "");
  expect(readComposerDraft(key)).toBe("");
});

it("uses memory after storage fills and honors a later external edit", () => {
  const data = new Map<string, string>();
  let full = false;
  vi.stubGlobal("localStorage", { getItem: (key: string) => data.get(key) ?? null, setItem: (key: string, value: string) => { if (full) throw new Error("quota"); data.set(key, value); }, removeItem: (key: string) => data.delete(key) });
  const key = composerDraftKey("session", "n", "p", "quota");
  const old = writeComposerDraft(key, "old");
  full = true;
  const latest = writeComposerDraft(key, "new");
  expect(readComposerDraft(key)).toBe("new");
  expect(clearComposerDraft(key, old)).toBe(false);
  data.set(key, JSON.stringify({ text: "external", version: "external" }));
  expect(clearComposerDraft(key, latest)).toBe(false);
  expect(readComposerDraft(key)).toBe("external");
});

it("preserves edits made after sending even after reload", async () => {
  const receipts = await import("../src/app/composerReceipts");
  const key = composerDraftKey("session", "n", "p", "reload-edit");
  const version = writeComposerDraft(key, "sent");
  receipts.watchComposerReceipt("reload-edit-request", Object.assign(vi.fn(), { draftKey: key, draftVersion: version }));
  writeComposerDraft(key, "new edit");
  vi.resetModules();
  const reloaded = await import("../src/app/composerReceipts");
  reloaded.acceptComposerReceipt("reload-edit-request", "real", "");
  expect(readComposerDraft(key)).toBe("new edit");
});

it("expires callbacks and leaves the draft intact", async () => {
  vi.useFakeTimers();
  try {
    const receipts = await import("../src/app/composerReceipts");
    const key = composerDraftKey("session", "n", "p", "expiry");
    const version = writeComposerDraft(key, "pending");
    const callback = Object.assign(vi.fn(), { draftKey: key, draftVersion: version });
    receipts.watchComposerReceipt("expiry-request", callback);
    vi.advanceTimersByTime(24 * 60 * 60 * 1000);
    expect(callback).toHaveBeenCalledWith("", "", false);
    expect(readComposerDraft(key)).toBe("pending");
    receipts.acceptComposerReceipt("expiry-request", "real", "");
    expect(callback).toHaveBeenCalledTimes(1);
  } finally { vi.useRealTimers(); }
});
