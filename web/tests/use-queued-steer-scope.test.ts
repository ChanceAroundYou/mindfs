import { beforeEach, expect, it, vi } from "vitest";

const harness = vi.hoisted(() => ({
  hooks: [] as any[], index: 0, pendingEffects: [] as any[],
  confirm: vi.fn(), alert: vi.fn(), steer: vi.fn(), listener: undefined as undefined | ((event: any) => void),
}));

vi.mock("react", () => ({
  useRef(initial: unknown) {
    const index = harness.index++;
    if (!harness.hooks[index]) harness.hooks[index] = { current: initial };
    return harness.hooks[index];
  },
  useState(initial: unknown) {
    const index = harness.index++;
    if (!harness.hooks[index]) harness.hooks[index] = { value: initial };
    const cell = harness.hooks[index];
    return [cell.value, (next: unknown) => { cell.value = typeof next === "function" ? (next as (value: unknown) => unknown)(cell.value) : next; }];
  },
  useEffect(effect: () => unknown, deps: unknown[]) {
    const index = harness.index++;
    const previous = harness.hooks[index];
    if (!previous || deps.some((value, i) => !Object.is(value, previous.deps[i]))) {
      harness.hooks[index] = { deps, cleanup: previous?.cleanup };
      harness.pendingEffects.push({ index, effect, cleanup: previous?.cleanup });
    }
  },
}));
vi.mock("../src/services/net/rootNode", () => ({ getRootNodeId: () => "node" }));
vi.mock("../src/services/session/sessionSteerResult", () => ({
  subscribeSettledSteer: (listener: (event: any) => void) => { harness.listener = listener; return () => { harness.listener = undefined; }; },
}));
vi.mock("../src/services/session", () => ({ sessionService: { steerQueuedMessage: harness.steer } }));
vi.mock("../src/services/dialog", () => ({ confirmDialog: harness.confirm, alertDialog: harness.alert }));
vi.mock("../src/i18n", () => ({ translateNow: (key: string) => key }));

import { useQueuedSteer } from "../src/app/useQueuedSteer";

function render(sessionKey: string, queue: any[]) {
  harness.index = 0;
  harness.pendingEffects = [];
  const result = useQueuedSteer({ actionBarQueuedMessages: queue, actionBarSession: { key: sessionKey, _nodeId: "node" }, currentRootId: "root", status: "connected" as any });
  for (const queued of harness.pendingEffects) {
    queued.cleanup?.();
    const cleanup = queued.effect();
    harness.hooks[queued.index].cleanup = cleanup;
  }
  return result;
}

const row = (overrides = {}) => ({ id: "same-id", content: "queued", steer_token: "token", ...overrides });
const flush = () => new Promise(resolve => setTimeout(resolve, 0));

beforeEach(() => {
  harness.hooks = [];
  harness.index = 0;
  harness.pendingEffects = [];
  harness.listener = undefined;
  harness.confirm.mockReset();
  harness.alert.mockReset();
  harness.steer.mockReset();
});

it("guides a Claude tool batch without prompting and blocks duplicate clicks", async () => {
  harness.steer.mockResolvedValue(true);
  const view = render("a", [row({ steer_mode: "tool_batch" })]);
  const first = view.handleSteerQueuedMessage("same-id", "token");
  const duplicate = view.handleSteerQueuedMessage("same-id", "token");
  await Promise.all([first, duplicate]);
  expect(harness.confirm).not.toHaveBeenCalled();
  expect(harness.steer).toHaveBeenCalledOnce();
});

it("a stale failed request cannot clear the same queue id in a new scope", async () => {
  let failOld!: (value: boolean) => void;
  let finishNew!: (value: boolean) => void;
  harness.steer.mockImplementationOnce(() => new Promise<boolean>(resolve => { failOld = resolve; }))
    .mockImplementationOnce(() => new Promise<boolean>(resolve => { finishNew = resolve; }));
  const first = render("a", [row()]);
  const oldRequest = first.handleSteerQueuedMessage("same-id", "token");
  await flush();
  const second = render("b", [row()]);
  const newRequest = second.handleSteerQueuedMessage("same-id", "token");
  await flush();
  expect(render("b", [row()]).actionBarQueuedMessages[0].steer_state).toBe("sending");
  failOld(false);
  await oldRequest;
  expect(harness.alert).not.toHaveBeenCalled();
  expect(render("b", [row()]).actionBarQueuedMessages[0].steer_state).toBe("sending");
  finishNew(true);
  await newRequest;
});

it("settled result arriving after the authoritative queue frame leaves no stale settlement marker", () => {
  render("a", [row({ steer_state: "sent" })]);
  harness.listener?.({ rootId: "root", sessionKey: "a", nodeId: "node", queueId: "same-id" });
  const result = render("a", [row({ steer_state: "sent" })]);
  expect(result.actionBarQueuedMessages[0].steer_state).toBe("sent");
});

it("retires a settled marker when its queue row disappears before the result frame", async () => {
  harness.steer.mockResolvedValue(true);
  render("a", [row()]);
  harness.listener?.({ rootId: "root", sessionKey: "a", nodeId: "node", queueId: "same-id" });
  render("a", []);
  const current = render("a", [row()]);
  const request = current.handleSteerQueuedMessage("same-id", "token");
  await flush();
  expect(render("a", [row()]).actionBarQueuedMessages[0].steer_state).toBe("sending");
  expect(harness.steer).toHaveBeenCalledOnce();
  await request;
});

it("only real waiting rows and refusals remain in the composer", () => {
  const placement = { user_seq: 7, mindfs_id: "m" };
  const queue = ["sent","sending","unknown","record_failed","rejected"].map((state,i) =>
    row({ id:String(i),steer_state:state,steer_token:undefined,steer_mode:"agy_prompt",steer_placement:placement }));
  queue.push(row({id:"waiting"}));
  expect(render("s",queue).actionBarQueuedMessages.map(item=>item.id)).toEqual(["4","waiting"]);
});
