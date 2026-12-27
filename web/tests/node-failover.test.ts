import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { applyNodesFromServer } from "../src/services/net/nodeRegistry";
import { appPath, wsURL } from "../src/services/net/base";
import { onHandshakeFailure } from "../src/services/net/nodeFailover";
import { protectedJSON } from "../src/services/net/api";

vi.mock("../src/services/net/bootstrap", () => ({ bootstrapService: { canUseProtectedAPI: () => true } }));
const url = "https://hasee.example/mindfs-wsl";
const relayUrl = "https://home.example/mindfs/relay/hasee-wsl";
const node = { id: "wsl", name: "wsl", url, relayUrl, remote: true };
const agents = () => appPath("/api/agents", node.id);
const request = vi.fn();
beforeEach(() => {
  vi.useFakeTimers();
  vi.stubGlobal("fetch", request.mockReset().mockImplementation(async () => Response.json([])));
  applyNodesFromServer([node]);
});
afterEach(() => {
  applyNodesFromServer([]);
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

test("直连网络失败后读取走中转，HTTP 与 WS 同步恢复直连", async () => {
  request.mockRejectedValueOnce(new TypeError("offline"));
  await protectedJSON(agents());
  expect(request.mock.calls.map(([input]) => input)).toEqual([url + "/api/agents", relayUrl + "/api/agents"]);
  expect(wsURL("/ws", undefined, node.id)).toBe(relayUrl.replace("https", "wss") + "/ws");
  request.mockResolvedValueOnce(Response.json({ ok: true }));
  await vi.advanceTimersByTimeAsync(30000);
  expect(agents()).toBe(url + "/api/agents");
});

test("直连探活挂起时给中转独立的时间预算，配置变化清除选择", async () => {
  request.mockImplementationOnce((_, init) => new Promise((_, reject) =>
    init.signal?.addEventListener("abort", () => reject(init.signal.reason))));
  const result = protectedJSON(agents(), {}, "probe");
  await vi.advanceTimersByTimeAsync(4000);
  expect(request).toHaveBeenCalledTimes(2);
  await result;
  expect(agents()).toContain(relayUrl);
  applyNodesFromServer([{ ...node, relayUrl: relayUrl + "-new" }]);
  expect(agents()).toContain(url);
});

test("网关故障走中转，中转也失败时不锁死", async () => {
  request.mockResolvedValueOnce(new Response(null, { status: 502 }))
    .mockRejectedValueOnce(new TypeError("both offline"));
  await expect(protectedJSON(agents())).rejects.toThrow("both offline");
  expect(agents()).toContain(url);
});

test("写请求、取消和业务错误不重放", async () => {
  request.mockRejectedValueOnce(new TypeError("offline"));
  await expect(protectedJSON(agents(), { method: "POST" })).rejects.toThrow();
  request.mockRejectedValueOnce(new DOMException("cancel", "AbortError"));
  await expect(protectedJSON(agents())).rejects.toThrow();
  request.mockResolvedValueOnce(new Response(null, { status: 403 }));
  await expect(protectedJSON(agents())).rejects.toMatchObject({ status: 403 });
  expect(request).toHaveBeenCalledTimes(3);
});

test("WS 握手失败后校验备用路径的实例身份，恢复探测失败继续走中转", async () => {
  applyNodesFromServer([{ ...node, instanceId: "wsl" }]);
  const target = wsURL("/ws", undefined, node.id);
  request.mockResolvedValueOnce(Response.json({ ok: true, instanceId: "wrong" }));
  await onHandshakeFailure(target);
  expect(agents()).toContain(url);
  request.mockResolvedValueOnce(Response.json({ ok: true, instanceId: "wsl" }));
  await onHandshakeFailure(target);
  expect(agents()).toContain(relayUrl);
  request.mockRejectedValueOnce(new TypeError("offline"));
  await vi.advanceTimersByTimeAsync(30000);
  expect(agents()).toContain(relayUrl);
  request.mockResolvedValueOnce(Response.json({ ok: true, instanceId: "wsl" }));
  await vi.advanceTimersByTimeAsync(30000);
  expect(agents()).toContain(url);
});

test("切换按节点隔离，保留查询参数，普通长请求不加截止时间", async () => {
  const edge = { id: "edge", name: "edge", url: "https://hasee.example/mindfs", relayUrl: "https://home.example/mindfs/relay/hasee" };
  applyNodesFromServer([node, edge]);
  request.mockRejectedValueOnce(new TypeError("offline"));
  await protectedJSON(url + "/api/sessions?user=abc&multi_root=1");
  expect(request.mock.calls[0][1].signal).toBeUndefined();
  expect(request.mock.calls[1][0]).toBe(relayUrl + "/api/sessions?user=abc&multi_root=1");
  expect(appPath("/api/agents", edge.id)).toBe(edge.url + "/api/agents");
  request.mockResolvedValueOnce(new Response(null, { status: 503 }));
  await protectedJSON(agents());
  expect(agents()).toContain(url);
});
