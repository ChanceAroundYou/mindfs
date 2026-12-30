import { afterEach, expect, it, vi } from "vitest";
import { useProjectNavigation } from "../src/app/useProjectNavigation";
import { readURLState } from "../src/shared/navigationURL";

const { effects, request, pending, syncNodes, receipt } = vi.hoisted(() => ({
  effects: [] as Array<() => void>, request: vi.fn(), pending: vi.fn(), syncNodes: vi.fn(), receipt: vi.fn(),
}));
vi.mock("react", async load => ({
  ...await load<typeof import("react")>(),
  useEffect: (run: () => () => void) => { const cleanup = run(); if (cleanup) effects.push(cleanup); },
  useRef: (current: unknown) => ({ current }),
  useMemo: (run: () => unknown) => run(),
}));
vi.mock("../src/services/net/nodeRegistry", () => ({
  getNodeById: (node: string) => node === "remote" ? { id: node } : undefined,
  isSelfNode: (node: string) => node === "local",
  syncNodesFromServer: syncNodes,
}));
vi.mock("../src/services/task/projectWorkspace", () => ({
  requireProjectNode: (node: string) => { if (node === "removed") throw new Error("unavailable"); return node; },
}));
vi.mock("../src/services/net/api", () => ({ protectedJSON: request }));
vi.mock("../src/services/net/base", () => ({
  appURL: (path: string, params: URLSearchParams, node: string) => node + path + "?" + params.toString(),
}));
vi.mock("../src/services/tasks", async () => ({ fetchTaskDetails: (await import("../src/services/task/crud")).fetchTaskDetails }));
vi.mock("../src/services/session", () => ({ sessionService: { markCompletionRead: receipt } }));
vi.mock("../src/services/net/replyPoller", () => ({ takePendingReplySession: pending }));

const id = "task_5023faed6bce833d";
const tap = { sessionKey: "task:" + id, rootId: "mindfs", nodeId: "remote" };
const item = { task: { id, root_id: "mindfs", status: "success" }, events: [{ id: "result" }] };
function mount(search = "?root=docs&node=pc&view=chat&session=original") {
  const entries = [new URL("https://app.test/" + search)];
  const history = {
    state: { mindfsIndex: 0 },
    pushState(state: any, _: string, url: string) { this.state = state; entries.push(new URL(url, entries.at(-1))); },
    replaceState(state: any, _: string, url: string) { this.state = state; entries[entries.length - 1] = new URL(url, entries.at(-1)); },
  };
  const win = new EventTarget();
  Object.defineProperties(win, { history: { value: history }, location: { get: () => entries.at(-1) } });
  vi.stubGlobal("window", win);
  const select = vi.fn(), session = vi.fn(), apply = vi.fn();
  useProjectNavigation({
    state: { currentRootId: "docs", currentRootNodeId: "pc", mainView: "chat", taskCreateProjectOptions: [],
      bootstrapState: { phase: "ready" }, rootEntries: [], setSelectedKanbanTaskId: select,
      taskDetailsById: {}, applyTaskDetails: apply },
    domain: { actionHandlers: {}, handleSessionChipClick: session }, view: {},
  } as any);
  return { select, session, apply, entries,
    open: (detail = tap) => win.dispatchEvent(new CustomEvent("mindfs:open-reply-session", { detail })) };
}
afterEach(() => {
  effects.splice(0).forEach(cleanup => cleanup());
  vi.unstubAllGlobals();
  vi.resetAllMocks();
});
const flush = () => new Promise(resolve => setTimeout(resolve, 0));

it.each([true, false])("opens the recorded task on its own node once (cold start %s)", async cold => {
  request.mockResolvedValue({ items: [{ task: { id: "wrong" } }, item] });
  if (cold) pending.mockReturnValueOnce(tap);
  const { open, select, session, apply, entries } = mount();
  await flush();
  open();
  await flush();
  expect(request).toHaveBeenCalledTimes(1);
  expect(request).toHaveBeenCalledWith("remote/api/tasks?root=mindfs&task_id=" + id);
  expect(apply).toHaveBeenCalledWith("mindfs", [{ ...item, task: { ...item.task, _nodeId: "remote" } }], false);
  expect(select).toHaveBeenCalledWith(id);
  expect(session).not.toHaveBeenCalled();
  expect(readURLState()).toMatchObject({ task: id, taskRoot: "mindfs", taskNode: "remote", session: "original" });
  expect(entries).toHaveLength(2);
  expect(receipt).toHaveBeenCalledTimes(1);
  expect(receipt).toHaveBeenCalledWith("mindfs", tap.sessionKey, "remote");
});

it("leaves the current page alone on malformed, missing, wrong-root and offline tasks", async () => {
  request.mockResolvedValueOnce({ items: [{ task: { id, root_id: "wrong" } }] })
    .mockResolvedValueOnce({ items: [] }).mockRejectedValueOnce(new Error("offline"));
  const { open, session, select, entries } = mount();
  open({ ...tap, sessionKey: "task: " });
  open({ ...tap, nodeId: "removed" });
  for (let n = 0; n < 3; n++) { open(); await flush(); }
  expect(request).toHaveBeenCalledTimes(3);
  expect(select).not.toHaveBeenCalled();
  expect(session).not.toHaveBeenCalled();
  expect(entries).toHaveLength(1);
  expect(receipt).not.toHaveBeenCalled();
});

it("does not let a late task replace a newer ordinary session notification", async () => {
  let finish!: (value: unknown) => void;
  request.mockReturnValueOnce(new Promise(resolve => { finish = resolve; }));
  const { open, session, select } = mount();
  open();
  open({ ...tap, sessionKey: "real-chat" });
  finish({ items: [item] });
  await flush();
  expect(session).toHaveBeenCalledTimes(1);
  expect(session).toHaveBeenCalledWith("real-chat", "mindfs", "remote");
  expect(select).not.toHaveBeenCalled();
});

it("restores an old task: session URL as a task, without selecting a chat", async () => {
  request.mockResolvedValue({ items: [item] });
  const { select, session } = mount("?root=mindfs&node=remote&session=task%3A" + id + "&view=chat");
  await flush();
  expect(readURLState()).toMatchObject({ task: id, taskNode: "remote", taskRoot: "mindfs", session: "", view: "board" });
  expect(session).not.toHaveBeenCalled();
  expect(select).toHaveBeenCalledWith(id);
});

it("ignores a late task after navigation, even if a different node has the same project", async () => {
  let finish!: (value: unknown) => void;
  request.mockReturnValueOnce(new Promise(resolve => { finish = resolve; }));
  const { open, apply, select } = mount();
  open();
  window.history.pushState({}, "", "?root=mindfs&node=pc&view=board");
  finish({ items: [item] });
  await flush();
  expect(apply).not.toHaveBeenCalled();
  expect(select).not.toHaveBeenCalled();
});

it("waits for the node registry on a cold remote task tap", async () => {
  const ready = Promise.withResolvers<void>();
  syncNodes.mockReturnValueOnce(ready.promise);
  request.mockResolvedValue({ items: [item] });
  pending.mockReturnValueOnce({ ...tap, nodeId: "slow" });
  const { select } = mount();
  expect(syncNodes).toHaveBeenCalledTimes(1);
  expect(request).not.toHaveBeenCalled();
  ready.resolve();
  await flush();
  expect(request).toHaveBeenCalledWith("slow/api/tasks?root=mindfs&task_id=" + id);
  expect(select).toHaveBeenCalledWith(id);
});
