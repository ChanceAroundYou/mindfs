import { afterEach, beforeEach, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({
  fetch: vi.fn(),
  json: vi.fn(),
  rootNode: "node-a" as string | undefined,
  cached: null as any,
  getSession: vi.fn(),
  syncExternalSession: vi.fn(),
  saveCachedSession: vi.fn(),
}));

vi.mock("../src/services/net/rootNode", () => ({ getRootNodeId: () => mocks.rootNode }));
vi.mock("../src/services/net/base", () => ({ appURL: (path: string) => `node-a:${path}` }));
vi.mock("../src/services/net/authGate", () => ({ currentUser: () => ({ id: "1", username: "alice" }) }));
vi.mock("../src/services/net/api", () => ({ protectedFetch: mocks.fetch, protectedJSON: mocks.json }));
vi.mock("../src/services/session", () => ({
  sessionService: { getSession: mocks.getSession, syncExternalSession: mocks.syncExternalSession },
}));
vi.mock("../src/services/session/sessionCacheStore", () => ({
  getCachedSession: async () => mocks.cached,
  saveCachedSession: mocks.saveCachedSession,
}));

import { deleteSession, setSessionArchived } from "../src/services/session/sessionApi";
import { syncSession } from "../src/services/session/sessionWindow";
import { clearSessionWindowCache, fetchSessionWindow } from "../src/services/session/sessionWindowFetch";

beforeEach(() => {
  vi.spyOn(console, "error").mockImplementation(() => {});
  mocks.fetch.mockReset();
  mocks.json.mockReset();
  mocks.getSession.mockReset();
  mocks.syncExternalSession.mockReset();
  mocks.saveCachedSession.mockReset();
  mocks.cached = null;
  mocks.rootNode = "node-a";
});

afterEach(() => vi.restoreAllMocks());

it("classifies only a DELETE 404 with the exact missing-session payload", async () => {
  mocks.fetch.mockResolvedValueOnce(new Response(JSON.stringify({ error: "session not found" }), { status: 404 }));
  expect(await deleteSession("root", "deleted")).toBe("missing");
  mocks.fetch.mockResolvedValueOnce(new Response(JSON.stringify({ error: "root not found" }), { status: 404 }));
  expect(await deleteSession("root", "gone-root")).toBe(false);
  mocks.fetch.mockResolvedValueOnce(new Response(JSON.stringify({ error: "session not found" }), { status: 500 }));
  expect(await deleteSession("root", "server-error")).toBe(false);
});

it("classifies only an archive 400 with the exact missing-session payload", async () => {
  mocks.json.mockRejectedValueOnce({ status: 400, payload: { error: "session not found" } });
  expect(await setSessionArchived("root", "deleted", true)).toBe("missing");
  mocks.json.mockRejectedValueOnce({ status: 400, payload: { error: "session is busy" } });
  expect(await setSessionArchived("root", "busy", true)).toBeNull();
  mocks.json.mockRejectedValueOnce({ status: 404, payload: { error: "session not found" } });
  expect(await setSessionArchived("root", "wrong-status", true)).toBeNull();
});

it("marks a missing GET for sync whether or not a cached session exists", async () => {
  const missing = Object.assign(new Error("session not found"), {
    status: 404,
    payload: { error: "session not found" },
  });
  mocks.getSession.mockRejectedValue(missing);
  const noCache = await syncSession("root", "deleted");
  expect(noCache.failure).toEqual({ status: 404, sessionMissing: true });
  expect(noCache.session).toBeNull();

  mocks.cached = { key: "deleted", exchanges: [{ seq: 1, role: "user" }] };
  const withCache = await syncSession("root", "deleted");
  expect(withCache.failure).toEqual({ status: 404, sessionMissing: true });
  expect(withCache.session).toEqual(mocks.cached);
  expect(mocks.saveCachedSession).not.toHaveBeenCalled();
});

it("keeps ordinary GET 404s and offline failures unclassified", async () => {
  mocks.getSession.mockRejectedValueOnce(Object.assign(new Error("root not found"), {
    status: 404, payload: { error: "root not found" },
  }));
  expect((await syncSession("missing-root", "s")).failure).toEqual({ status: 404 });
  mocks.getSession.mockRejectedValueOnce(new Error("offline"));
  expect((await syncSession("root", "s")).failure).toEqual({ status: 0 });
});

it("clears only the exact session window cache key", async () => {
  const window = (key: string) => ({ session: { key, exchanges: [] }, window_meta: { total: 0 } });
  mocks.json.mockResolvedValueOnce(window("s"));
  mocks.json.mockResolvedValueOnce(window("s-long"));
  await fetchSessionWindow("root", "s", { latest: 8, reuseWithinMs: 2000 });
  await fetchSessionWindow("root", "s-long", { latest: 8, reuseWithinMs: 2000 });
  clearSessionWindowCache("root", "s");
  mocks.json.mockResolvedValueOnce(window("s-refresh"));
  await fetchSessionWindow("root", "s", { latest: 8, reuseWithinMs: 2000 });
  await fetchSessionWindow("root", "s-long", { latest: 8, reuseWithinMs: 2000 });
  expect(mocks.json).toHaveBeenCalledTimes(3);
});
