import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { uploadFiles } from "../src/services/upload";
import { useActionBarHandlers } from "../src/components/action/useActionBarHandlers";
import { composerDraftKey, readComposerDraft, subscribeComposerDraft, writeComposerDraft } from "../src/components/action/composerDraft";
import { acceptComposerReceipt, rejectComposerReceipt, watchComposerReceipt, type ReceiptCallback } from "../src/app/composerReceipts";

vi.mock("../src/services/upload", async importOriginal => ({
  ...await importOriginal<typeof import("../src/services/upload")>(),
  uploadFiles: vi.fn(),
}));

afterEach(() => vi.unstubAllGlobals());

beforeEach(() => {
  const data = new Map<string, string>();
  vi.stubGlobal("localStorage", {
    getItem: (key: string) => data.get(key) ?? null,
    setItem: (key: string, value: string) => data.set(key, value),
    removeItem: (key: string) => data.delete(key),
  });
  vi.stubGlobal("requestAnimationFrame", () => 0);
});

type Params = Parameters<typeof useActionBarHandlers>[0];

function composer(scene: "router" | "session", extra: Partial<Params> = {}) {
  const key = composerDraftKey(scene, "home", "p", "A");
  const current = { current: key };
  let text = "latest text";
  writeComposerDraft(key, text);
  const stop = subscribeComposerDraft(changed => {
    if (changed === current.current) text = readComposerDraft(changed);
  });
  let resolve!: () => void;
  let reject!: (e: Error) => void;
  const request = new Promise<void>((yes, no) => { resolve = yes; reject = no; });
  const send = vi.fn((...args: unknown[]) => {
    if (scene === "session") watchComposerReceipt("request", args[9] as ReceiptCallback);
    return request;
  });
  const noop = () => {};
  let submit!: () => Promise<void>;
  function Probe() {
    submit = useActionBarHandlers({
      mode: "chat", agent: "codex", currentRootId: "p", isConnected: true,
      currentSession: { key: "A", projectNodeId: scene === "router" ? "home" : undefined },
      serializedInput: "lagging", setSerializedInput: (value: string) => writeComposerDraft(key, value),
      editorRef: { current: { getSerializedText: () => text, clear: () => { text = ""; } } },
      draftKey: key, currentDraftKeyRef: current, pendingAttachments: [], removePendingAttachment: noop, onSendMessage: send,
      inputHistoryDraftRef: { current: "" }, uploadAbortRef: { current: null },
      candidates: { candidates: [], setCandidates: noop, setActiveCandidateIndex: noop },
      setActiveToken: noop, setUploadProgress: noop, setInputHistoryIndex: noop, setSending: noop,
      setCreateWorktree: noop, setWorktreeBranchMode: noop, setWorktreeBranch: noop,
      resetEditorHeight: noop, t: noop, ...extra,
    } as unknown as Params).handleSend;
    return null;
  }
  renderToStaticMarkup(createElement(Probe));
  return { key, current, text: () => text, submit, send, stop, resolve, reject };
}

for (const scene of ["router", "session"] as const) {
  it(`${scene} clears before the transport returns and keeps the next edit`, async () => {
    const c = composer(scene);
    const done = c.submit();
    expect(c.send.mock.calls[0][0]).toBe("latest text");
    expect(c.text()).toBe("");
    expect(readComposerDraft(c.key)).toBe("");
    writeComposerDraft(c.key, "new draft");
    c.resolve();
    await done;
    if (scene === "session") acceptComposerReceipt("request", "A", "");
    expect(c.text()).toBe("new draft");
    c.stop();
  });

  it(`${scene} restores only the original draft on failure after navigation`, async () => {
    const c = composer(scene);
    const done = c.submit();
    expect(readComposerDraft(c.key)).toBe("");
    c.current.current = composerDraftKey(scene, "home", "p", "B");
    writeComposerDraft(c.current.current, "other");
    if (scene === "router") c.reject(new Error("write failed"));
    else c.resolve();
    await done;
    if (scene === "session") rejectComposerReceipt("request");
    expect(readComposerDraft(c.key)).toBe("latest text");
    expect(c.text()).toBe("other");
    c.stop();
  });
}

it("does not restore a rejected message over a newer edit, even when edited back to blank", async () => {
  const c = composer("session");
  const done = c.submit();
  c.resolve();
  await done;
  writeComposerDraft(c.key, "new draft");
  writeComposerDraft(c.key, "");
  rejectComposerReceipt("request");
  expect(c.text()).toBe("");
  c.stop();
});

it("keeps a disconnected draft and skips transport", async () => {
  const c = composer("session", { isConnected: false });
  await c.submit();
  expect(c.text()).toBe("latest text");
  expect(c.send).not.toHaveBeenCalled();
  c.stop();
});

it("does not put an unconfirmed send back in the editor when receipt tracking expires", async () => {
  vi.useFakeTimers();
  const c = composer("session");
  try {
    const done = c.submit();
    c.resolve();
    await done;
    vi.advanceTimersByTime(24 * 60 * 60 * 1000);
    expect(c.text()).toBe("");
    expect(readComposerDraft(c.key)).toBe("");
  } finally {
    c.stop();
    vi.useRealTimers();
  }
});

it("restores the flushed input if pending model configuration fails before dispatch", async () => {
  const c = composer("session", { pendingReset: Promise.resolve(null) });
  const done = c.submit();
  expect(c.text()).toBe("");
  await done;
  expect(c.text()).toBe("latest text");
  expect(c.send).not.toHaveBeenCalled();
  c.stop();
});

it("restores the text and retains the attachment when upload is cancelled", async () => {
  const abort = Object.assign(new Error("cancelled"), { name: "AbortError" });
  vi.mocked(uploadFiles).mockRejectedValueOnce(abort);
  const removePendingAttachment = vi.fn();
  const c = composer("session", {
    pendingAttachments: [{ id: "file", file: {} as File }],
    removePendingAttachment,
  });
  const done = c.submit();
  expect(c.text()).toBe("");
  await done;
  expect(c.text()).toBe("latest text");
  expect(c.send).not.toHaveBeenCalled();
  expect(removePendingAttachment).not.toHaveBeenCalled();
  c.stop();
});
