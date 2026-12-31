import { afterEach, expect, it, vi } from "vitest";
import { createRealtimeWsHandlers } from "../src/app/realtimeWsHandlers";
import { SessionConnectionManager } from "../src/services/session/sessionConnectionManager";

vi.mock("../src/services/net/base", async original => ({
  ...await original<typeof import("../src/services/net/base")>(),
  wsURL: (_path: string, _params: URLSearchParams, node: string) => "ws://" + node,
}));

class Socket {
  static OPEN = 1;
  static CONNECTING = 0;
  static sockets: Socket[] = [];
  readyState = Socket.CONNECTING;
  onopen?: () => void;
  onclose?: (event: object) => void;
  constructor(public url: string) { Socket.sockets.push(this); }
  open() { this.readyState = Socket.OPEN; this.onopen?.(); }
  close() { this.readyState = 3; this.onclose?.({code:1006}); }
}

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  Socket.sockets = [];
});

function fixture() {
  vi.useFakeTimers();
  vi.stubGlobal("WebSocket", Socket);
  vi.stubGlobal("window", { setTimeout, setInterval, addEventListener: vi.fn() });
  const currentRootIdRef = { current: "one" };
  const refreshManagedRoots = vi.fn(), replay = vi.fn(), emit = vi.fn();
  const handlers = createRealtimeWsHandlers({
    refs: { currentRootIdRef, sessionsRef: { current: [] }, pendingRequestRef: { current: {} },
      boundSessionByRootRef: { current: {} } },
    setters: { setStatus: vi.fn() },
    actions: { refreshManagedRoots, scheduleSessionListReload: vi.fn() },
    values: { multiProjectSessionsEnabled: false },
  } as any, { replayTargetsForAllRoots: replay } as any);
  const connection = new SessionConnectionManager("test", new Map(), {
    emit(event) {
      emit(event.type);
      handlers[event.type]?.(event, event.payload || {});
    },
    emitDecrypted: vi.fn(),
  });
  connection.connect("one", "fn");
  Socket.sockets[0].open();
  expect(emit).toHaveBeenCalledWith("ws.connected");
  vi.clearAllMocks();
  return { connection, currentRootIdRef, replay, refreshManagedRoots, emit };
}

it("selects a different project on a live socket without reconnect, dirs or a second window replay", () => {
  const { connection, currentRootIdRef, replay, refreshManagedRoots, emit } = fixture();
  currentRootIdRef.current = "two";
  connection.connect("two", "fn");
  connection.connect("two", "fn");
  expect(Socket.sockets).toHaveLength(1);
  expect(emit).not.toHaveBeenCalled();
  expect(refreshManagedRoots).not.toHaveBeenCalled();
  expect(replay).not.toHaveBeenCalled();

  Socket.sockets[0].close();
  vi.advanceTimersByTime(1000);
  Socket.sockets[1].open();
  expect(emit).toHaveBeenCalledWith("ws.reconnected");
  expect(replay).toHaveBeenCalledWith("two", expect.objectContaining({ type: "ws.reconnected" }));
  expect(refreshManagedRoots).toHaveBeenCalledWith();
});

it("refreshes the destination node and restores subscriptions on a real node change", () => {
  const { connection, replay, refreshManagedRoots, emit } = fixture();
  connection.connect("one", "pc");
  expect(Socket.sockets[1].url).toBe("ws://pc");
  expect(replay).not.toHaveBeenCalled();
  Socket.sockets[1].open();
  expect(emit).toHaveBeenCalledWith("ws.reconnected");
  expect(replay).toHaveBeenCalledWith("one", expect.objectContaining({ type: "ws.reconnected", payload: { switchedNode: "pc" } }));
  expect(refreshManagedRoots).toHaveBeenCalledWith({ connectedNode: "pc" });
});
