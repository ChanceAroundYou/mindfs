import { describe, it, expect, vi } from "vitest";
import { applyWorkspaceDelta, fetchWorkspaceSnapshot, fetchWorkspace, updateWorkspace, type Workspace } from "../src/services/task/projectWorkspace";
import { awaitingReply, latestReplyNotice, mergeExchanges, projectCounts, readChatWindow } from "../src/components/task/useProjectWorkspace";
import { projectRows } from "../src/components/task/projectChatRows";
vi.mock("../src/services/net/api", () => ({ protectedFetch: (...a: Parameters<typeof fetch>) => fetch(...a) }));
vi.mock("../src/services/net/nodeRegistry", () => ({
  getNodeById: (id: string) => id === "edge" ? {id,relayUrl:"/relay/edge"} : null,
  nodeRouteBase: (node: {relayUrl:string} | null) => node?.relayUrl,
}));
vi.mock("../src/services/net/base", () => ({
  appURL: (url: string, q: URLSearchParams, node: string) => (node==="edge"?"/relay/edge":"") + url + "?" + q,
}));
vi.mock("../src/services/dialog", () => ({ confirmDialog: async () => false }));

describe("project workspace", () => {
  it.each(["project_origin", "project_account", "project_binding"])("preserves the workspace denial reason %s", async (code) => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValueOnce(Response.json({code}, {status: 403})));
    try {
      await expect(fetchWorkspace("x", "local")).rejects.toMatchObject({ reason: code });
    } finally { vi.unstubAllGlobals(); }
  });
  it("never routes a remote project with the same root to this controller", async () => {
    await expect(fetchWorkspace("x", "other")).rejects.toThrow();
    await expect(fetchWorkspace("x", "")).rejects.toThrow();
  });
  it("uses the selected relay for both the project view and confirmed write", async () => {
    const mock = vi.fn().mockResolvedValueOnce(Response.json({root_id:"x",token:"edge-v1",enabled:false}))
      .mockResolvedValueOnce(new Response(null,{status:204}));
    vi.stubGlobal("fetch",mock);
    try {
      const view=await fetchWorkspace("x","edge");
      await updateWorkspace("x","edge",view.token,{action:"initialize"});
      expect(mock.mock.calls.map(([url])=>url)).toEqual(Array(2).fill("/relay/edge/api/project-workspace?root_id=x"));
      await expect(fetchWorkspace("x","deleted")).rejects.toThrow();
      expect(mock).toHaveBeenCalledTimes(2);
    } finally {vi.unstubAllGlobals();}
  });
  it("checks response identity and posts the confirmed version only", async () => {
    const mock = vi
      .fn()
      .mockResolvedValueOnce(Response.json({ root_id: "other" }))
      .mockResolvedValueOnce(new Response(null, { status: 204, headers: { "X-Project-Message-ID": "pmsg_user" } }));
    vi.stubGlobal("fetch", mock);
    try {
      await expect(fetchWorkspace("x", "local")).rejects.toThrow();
      expect(await updateWorkspace("x", "local", "v1", { action: "message", request_id: "one", body: "test" })).toBe("pmsg_user");
      expect(mock.mock.calls[1][0]).toBe("/api/project-workspace?root_id=x");
      expect(JSON.parse(mock.mock.calls[1][1].body)).toEqual({
        action: "message",
        token: "v1",
        request_id: "one",
        body: "test",
      });
    } finally {
      vi.unstubAllGlobals();
    }
  });
  it("targets a single project message and surfaces stale stop requests", async () => {
    const mock = vi.fn().mockResolvedValueOnce(new Response(null, { status: 409 }));
    vi.stubGlobal("fetch", mock);
    try {
      await expect(updateWorkspace("x", "edge", "v1", { action: "stop", message_id: "pmsg_1" })).rejects.toThrow();
      expect(mock.mock.calls[0][0]).toBe("/relay/edge/api/project-workspace?root_id=x");
      expect(JSON.parse(mock.mock.calls[0][1].body)).toEqual({
        action: "stop", token: "v1", message_id: "pmsg_1",
      });
    } finally { vi.unstubAllGlobals(); }
  });
  it("merges a delayed answer by message id and keeps older pages", () => {
    const item = { id: "one", seq: 1, state: "received", body: "?" };
    const newer = { ...item, id: "two", seq: 2 };
    const answer = { ...newer, state: "processed", answer: "Yes" };
    expect(mergeExchanges([item, newer], [answer])).toEqual([item, answer]);
  });
  it("preserves previously loaded page tools when a tail refresh omits their page", () => {
    const old = [{ id: "m", seq: 1, body: "x", state: "processed", tools: [{ id: 1, name: "inspect", status: "complete" }] }];
    const refreshed = mergeExchanges(old, [{ id: "m", seq: 1, body: "x", state: "processed" }]);
    expect(refreshed[0].tools).toEqual(old[0].tools);
  });
  it("only counts this project's open and completed tasks", () => {
    const t = { root_id: "a", status: "running", id: "a" };
    expect(
      projectCounts("a", [
        t,
        { ...t, id: "b", status: "success" },
        { ...t, id: "c", root_id: "b" },
        { ...t, id: "d", archived_at: "x" },
        { ...t, id: "e", status: "cancelled" },
      ] as any),
    ).toEqual({ total: 2, done: 1, running: 1, waiting: 0 });
  });
});

describe("project chat history", () => {
  const rows = Array.from({length: 65}, (_, i) => ({
    id: String(i), seq: i * 3 + 1, body: "同文 #297", answer: String(i), state: "processed",
  }));
  const read = async (before?: number) => {
    const candidates = rows.filter(m => !before || m.seq < before);
    return { project_id: "p", messages: candidates.slice(-30),
      next_before: candidates.length > 30 ? candidates.at(-30)!.seq : 0 } as Workspace;
  };
  it("bridges reconnect bursts and resolves a pending reply outside the latest page", async () => {
    const pending = { ...rows[2], answer: undefined, state: "consumed" };
    const prior = [pending, ...rows.slice(3, 34)];
    const fetch = vi.fn(read);
    const result = await readChatWindow(fetch, "p", prior);
    expect(fetch.mock.calls.map(([before]) => before)).toEqual([undefined, rows[35].seq, rows[5].seq]);
    expect(result.history).toEqual(rows);
    expect(result.nextBefore).toBe(0);
  });
  it("keeps the oldest cursor on poll, follows the server across short pages and stops on exact multiples", async () => {
    const first = await readChatWindow(read, undefined, []);
    const older = await readChatWindow(read, "p", first.history, first.nextBefore);
    expect(older.nextBefore).toBe(rows[5].seq);
    const poll = await readChatWindow(read, "p", older.history);
    expect(poll.nextBefore).toBeUndefined();
    expect(poll.history).toBe(older.history);
    const exact = await readChatWindow(async () => ({...await read(), next_before: 0}), "p", []);
    expect(exact.nextBefore).toBe(0);
    const short = await readChatWindow(async () => ({...await read(), messages:[rows[35]]}), "p", []);
    expect(short.nextBefore).toBe(rows[35].seq);
  });
  it("joins each page's calls only to its own visible message, including tool-only updates", async () => {
    const call = {id: 1, name: "inspect_task", status: "complete"};
    const hidden = {id: 2, name: "project_inspect", status: "running"};
    const prior = [{...rows[3], state:"consumed", answer:undefined}];
    const pages = async (before?: number) => ({
      ...await read(before), tools: {hidden:[hidden], [before === rows[5].seq ? "3" : "64"]:[call]},
    });
    const first = await readChatWindow(pages, "p", prior);
    expect(first.history[3].tools).toEqual([call]);
    expect(first.history[64].tools).toEqual([call]);
    expect(first.history.flatMap(m => m.tools ?? [])).toEqual([call, call]);
    const done = {...call, status:"failed"};
    const updated = await readChatWindow(async () => ({...await read(), tools: {"64":[done], hidden:[hidden]}}), "p", first.history);
    expect(updated.history[64].tools).toEqual([done]);
    expect(updated.history[3]).toBe(first.history[3]);
    expect(updated.history[63].tools).toBeUndefined();
  });
  it("fills a reconnect gap once without revisiting an old unknown turn on every poll", async () => {
    const fetch = vi.fn(read);
    const old = { ...rows[0], answer: undefined, phase: "unknown" as const, state: "consumed" };
    const burst = await readChatWindow(fetch, "p", [old,rows[1]]);
    expect(burst.history).toEqual(rows);
    expect(fetch).toHaveBeenCalledTimes(3);
    fetch.mockClear();
    await readChatWindow(fetch, "p", [old, ...rows.slice(1)]);
    expect(fetch).toHaveBeenCalledTimes(1);
  });
  it("reconciles a stopped orphan on an older page and retires its cached running tool", async () => {
    const old = { ...rows[1], state: "consumed", phase: "unknown" as const, answer: undefined,
      tools: [{ id: 2, name: "project_tasks", status: "running" }] };
    const prior = [old, ...rows.slice(2)];
    const result = await readChatWindow(read, "p", prior, undefined, old.id);
    expect(result.history[1].answer).toBe(rows[1].answer);
    expect(result.history[1].tools?.[0].status).toBe("unknown");
  });
  it("uses the old cursor only if missing and rejects a stalled read", async () => {
    const legacy = async () => ({...await read(), next_before: undefined});
    expect((await readChatWindow(legacy, undefined, [])).nextBefore).toBe(rows[35].seq);
    await expect(readChatWindow(legacy, "p", [rows[0]])).rejects.toThrow("invalid history cursor");
  });
  it("never joins pages across bindings", async () => {
    const changed = async (before?: number) => ({ ...await read(before), project_id: before ? "other" : "p" });
    await expect(readChatWindow(changed, "p", [rows[0]])).rejects.toThrow("project changed");
  });
  it("rejects stalled or invalid direct pagination before merging any history", async () => {
    for (const next_before of [42, 43, -1, 0.5]) {
      const invalid = async () => ({ ...await read(42), next_before });
      await expect(readChatWindow(invalid, "p", rows.slice(15), 42)).rejects.toThrow("invalid history cursor");
    }
    const changed = async (before?: number) => ({ ...await read(before), project_id: "new" });
    expect((await readChatWindow(changed, "p", rows.slice(15), 42)).history).toEqual(rows.slice(-30));
  });
});

it("does not treat old unknown, failed or answered turns as awaiting a reply", () => {
  const turn = { id: "old", seq: 1, body: "hello", state: "consumed" };
  expect(awaitingReply(turn)).toBe(true);
  expect(awaitingReply({ ...turn, phase: "unknown" })).toBe(false);
  expect(awaitingReply({ ...turn, phase: "failed" })).toBe(false);
  expect(awaitingReply({ ...turn, answer: "done" })).toBe(false);
});

it("shows only the latest unresolved user message outcome and suppresses it during a newer turn", () => {
  const old = { id: "old", seq: 2, body: "older", state: "consumed", phase: "unknown" as const, failure_code: "provider_unavailable" };
  const latest = { id: "new", seq: 3, body: "latest", state: "consumed", phase: "unknown" as const, failure_code: "provider_unavailable" };
  expect(latestReplyNotice([old, latest])).toBe("provider_unavailable");
  expect(latestReplyNotice([{ ...latest, failure_code: undefined }])).toBe("unknown");
  expect(latestReplyNotice([{ ...latest, state: "failed", phase: "failed" }])).toBe("failed");
  expect(latestReplyNotice([latest, { id: "newer", seq: 4, body: "next", state: "consumed", phase: "thinking" }])).toBeUndefined();
  expect(latestReplyNotice([latest], true)).toBeUndefined();
  expect(latestReplyNotice([{ ...latest, answer: "done" }])).toBeUndefined();
});

it("reconstructs an incremental Router window, including moved rows and cleared activity", async () => {
  const fp = (n: number) => n.toString(16).padStart(24, "0");
  const revision = (...parts: number[]) => parts.map(fp).join(".");
  const row = { id: "old", seq: 2, state: "consumed", body: "earlier", answer: "done" };
  const added = { id: "new", seq: 3, state: "received", body: "new question" };
  const view = { root_id: "x", token: "edge-v1", enabled: true, project_id: "p", messages: [row] } as Workspace;
  const initial = applyWorkspaceDelta({
    revision: revision(1, 2, 3, 4), view, runtime: { activity: "tool", tools: { old: [] } },
    changed: { 0: { ...row, id: "evicted", seq: 1 }, 1: row },
  });
  const delta = { revision: revision(1, 5, 4, 6), runtime: { reply_pending: true }, changed: { 1: added } };
  const mock = vi.fn().mockResolvedValueOnce(Response.json(delta))
    .mockResolvedValueOnce(new Response(null, { status: 204 }))
    .mockResolvedValueOnce(Response.json(view));
  vi.stubGlobal("fetch", mock);
  try {
    const next = await fetchWorkspaceSnapshot("x", "local", undefined, initial);
    expect(next.view.messages).toEqual([row, added]);
    expect(next.view.activity).toBeUndefined();
    expect(next.view.tools).toBeUndefined();
    expect(next.view.reply_pending).toBe(true);
    expect(await fetchWorkspaceSnapshot("x", "local", undefined, next)).toBe(next);
    expect((await fetchWorkspaceSnapshot("x", "local", undefined, null)).view).toEqual(view);
    expect(mock.mock.calls[0][0]).toContain("since=" + initial.revision);
  } finally { vi.unstubAllGlobals(); }
});

it("preserves a delivery through full reads, pagination and incremental refresh", async () => {
  const fp = (n: number) => n.toString(16).padStart(24, "0");
  const revision = (...parts: number[]) => parts.map(fp).join(".");
  const original = { id: "user", seq: 1, body: "Deliver", answer: "Started", state: "processed" };
  const delivery = { id: "delivery", seq: 2, kind: "delivery" as const, body: "", answer: "Archived", state: "processed", at: "2026-12-31T12:00:00Z", answered_at: "2026-12-31T12:00:01Z" };
  const view = { root_id: "x", token: "v1", enabled: true, project_id: "p", messages: [original], next_before: 0 } as Workspace;
  const initial = applyWorkspaceDelta({ revision: revision(1, 2, 3), view, runtime: { next_before: 0 }, changed: { 0: original } });
  const updated = applyWorkspaceDelta({ revision: revision(1, 2, 3, 4), changed: { 1: delivery } }, initial);
  const refresh = await readChatWindow(async () => updated.view, "p", [original]);
  expect(refresh.history).toEqual([original, delivery]);
  const full = await readChatWindow(async () => updated.view, undefined, []);
  expect(full.history).toEqual(refresh.history);
  const older = await readChatWindow(async () => ({...updated.view, messages: [original], next_before: 0}), "p", [delivery], 2);
  expect(older.history).toEqual(refresh.history);
  expect(older.history.flatMap(m => projectRows(m)).map(row => [row.role, row.content])).toEqual([
    ["user", "Deliver"], ["assistant", "Started"], ["assistant", "Archived"],
  ]);
  expect(awaitingReply(delivery)).toBe(false);
  expect(awaitingReply({...delivery, state: "consumed", answer: undefined})).toBe(false);
  const failed = {...original, answer: undefined, state: "failed", phase: "failed" as const};
  expect(latestReplyNotice([failed, delivery])).toBe("failed");
  expect(latestReplyNotice([delivery])).toBeUndefined();
  expect(mergeExchanges([{...delivery, kind: undefined}], [delivery])[0].kind).toBe("delivery");
});
