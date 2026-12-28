import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { expect, test, vi } from "vitest";
import { useSendMessage } from "../src/app/useSendMessage";
import { selectSessionStatus } from "../src/shared/sessionStatus";

const dispatch = vi.hoisted(() => vi.fn());
vi.mock("../src/services/session", () => ({ sessionService: { sendMessage: dispatch, createRequestId: () => "req" } }));
vi.mock("../src/i18n", () => ({ useI18n: () => ({ t: (key: string) => key }) }));
vi.mock("../src/services/prefs/context", () => ({ buildClientContext: () => ({}) }));
vi.mock("../src/services/net/error", () => ({ reportError: vi.fn() }));
vi.mock("../src/renderer/viewCatalog", () => ({ getViewModeSystemPrompt: vi.fn() }));

test.each([
  { ok: true, queued: false },
  { ok: false, queued: false },
  { ok: true, queued: true },
])("发送前后图标保持同一轮身份 $ok $queued", async ({ ok, queued }) => {
  dispatch.mockClear();
  const prev = { key: "s", agent: "claude", type: "chat", model: "haiku", root_id: "r",
    exchanges: [{ role: "agent", agent: "claude", model: "haiku" }] };
  const cache = { s: prev };
  let groups = ["home", "other"].map(_nodeId => ({ rootId: "r", _nodeId, sessions: [{...prev, _nodeId}] }));
  let pending = queued;
  const noop = () => {};
  const params = {
    currentRootIdRef: { current: "r" }, selectedSessionRef: { current: prev },
    currentSessionRef: { current: prev }, sessionCacheRef: { current: cache },
    fileRef: { current: null }, mainViewRef: { current: "session" },
    getNodeIdForRoot: () => "home", scopedRootKey: () => "r", rootSessionKey: () => "s",
    boundSessionByRootRef: { current: { r: "s" } }, interactionModeRef: { current: "main" },
    pendingRequestRef: { current: {} }, pendingDraftRef: { current: null },
    drawerSessionByRootRef: { current: {} }, slashCommandResults: {},
    resolvePendingForSession: () => pending,
    setMultiProjectSessionPending: (_r: string, _s: string, value: boolean) => { pending = value; },
    setMultiProjectSessionGroups: (fn: (prev: typeof groups) => typeof groups) => { groups = fn(groups); },
    clearLocalPendingForSession: () => { pending = false; },
    sessionWrites: { patchItems: noop, canonicalPatch: noop }, updateSessionAgentForKey: vi.fn(), bumpCacheVersion: noop,
    setDrawerSessionForRoot: noop, setBoundSessionForRoot: noop, setSlashCommandResults: noop,
    clearSlashCommandResultForSession: noop, setInteractionMode: noop, setDrawerOpenForRoot: noop,
  };
  let send!: ReturnType<typeof useSendMessage>["handleSendMessage"];
  function Harness() {
    send = useSendMessage(params as unknown as Parameters<typeof useSendMessage>[0]).handleSendMessage;
    return null;
  }
  renderToStaticMarkup(createElement(Harness));
  let ack!: (value: boolean) => void;
  dispatch.mockImplementation(() => new Promise(resolve => { ack = resolve; }));
  const result = send("test", "chat", "codex", "gpt-6-luna");
  expect(dispatch).toHaveBeenCalledOnce();
  if (queued) {
    expect(params.updateSessionAgentForKey).not.toHaveBeenCalled();
    expect(groups[0].sessions[0].agent).toBe("claude");
    expect(selectSessionStatus(cache.s.exchanges, { pending }).agent).toBe("claude");
    ack(ok);
    await result;
    return;
  }
  expect(selectSessionStatus(cache.s.exchanges, { pending }).agent).toBe("codex");
  expect(groups.map(group => group.sessions[0].agent)).toEqual(["codex", "claude"]);
  ack(ok);
  if (ok) await result;
  else await expect(result).rejects.toThrow();
  if (!ok) {
    expect(groups[0].sessions[0].agent).toBe("claude");
    expect(selectSessionStatus(cache.s.exchanges, { pending }).agent).toBe("claude");
  }
});
