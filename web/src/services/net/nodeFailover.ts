import type { NodeConnection } from "./nodeTableNormalize";

// 路由选择只属于本客户端。节点表去重、同步和编辑始终使用配置地址。
type Route = {
  direct: string;
  relay: string;
  instance?: string;
  viaRelay: boolean;
  timer?: ReturnType<typeof setTimeout>;
};
const routes = new Map<string, Route>();
const listeners = new Set<() => void>();
export function subscribeRoutes(listener: () => void) {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

export function syncRoutes(nodes: NodeConnection[]) {
  const ids = new Set<string>();
  for (const node of nodes) {
    if (!node.url || !node.relayUrl || node.url === node.relayUrl) continue;
    ids.add(node.id);
    const old = routes.get(node.id);
    if (old?.direct === node.url && old.relay === node.relayUrl && old.instance === node.instanceId) continue;
    clearTimeout(old?.timer);
    routes.set(node.id, { direct: node.url, relay: node.relayUrl, instance: node.instanceId, viaRelay: false });
  }
  for (const [id, route] of routes) {
    if (ids.has(id)) continue;
    clearTimeout(route.timer);
    routes.delete(id);
  }
}

export function usesRelay(node: NodeConnection) {
  return !!node.relayUrl && (!node.url || !!routes.get(node.id)?.viaRelay);
}

function select(id: string, route: Route, relay: boolean) {
  if (routes.get(id) !== route || route.viaRelay === relay) return;
  route.viaRelay = relay;
  clearTimeout(route.timer);
  if (relay) scheduleRecovery(id, route);
  listeners.forEach(listener => listener());
}

function scheduleRecovery(id: string, route: Route) {
  route.timer = setTimeout(async () => {
    const timer = route.timer;
    const healthy = await checkHealth(route.direct, route.instance);
    if (routes.get(id) !== route || timer !== route.timer || !route.viaRelay) return;
    if (healthy) select(id, route, false);
    else scheduleRecovery(id, route);
  }, 30000);
}

async function checkHealth(base: string, instance?: string) {
  try {
    const res = await probeFetch(base + "/health", { cache: "no-store" });
    if (!res.ok) return false;
    const info = await res.json();
    return info.ok === true && (!instance || instance === info.instanceId);
  } catch {
    return false;
  }
}

// 只给探活设截止时间；调用方取消时两条路径都必须停。
async function probeFetch(url: string, init: RequestInit) {
  const controller = new AbortController();
  const cancel = () => controller.abort(init.signal?.reason);
  init.signal?.addEventListener("abort", cancel, { once: true });
  if (init.signal?.aborted) cancel();
  const timer = setTimeout(() => controller.abort(new DOMException("node probe timeout", "TimeoutError")), 4000);
  try {
    return await fetch(url, { ...init, signal: controller.signal });
  } finally {
    clearTimeout(timer);
    init.signal?.removeEventListener("abort", cancel);
  }
}

function matchRoute(url: string) {
  for (const [id, route] of routes) {
    for (const base of [route.direct, route.relay]) {
      if (!url.startsWith(base + "/")) continue;
      const suffix = url.slice(base.length);
      if (/^\/(api\/|health(?:\?|$)|ws(?:\?|$))/.test(suffix)) {
        return { id, route, suffix, relay: base === route.relay };
      }
    }
  }
}

// 握手失败时先验证另一条通道，已有会话按原退避策略重连。
export async function onHandshakeFailure(target: string) {
  const match = matchRoute(target.replace(/^ws/, "http"));
  if (!match) return;
  const { id, route, relay } = match;
  if (relay !== route.viaRelay) return;
  if (await checkHealth(relay ? route.direct : route.relay, route.instance)) select(id, route, !relay);
}

export async function fetchNodeRead(input: RequestInfo | URL, init: RequestInit, mode: "normal" | "probe" = "normal") {
  if (typeof input !== "string" || !["GET", "HEAD"].includes((init.method || "GET").toUpperCase()) || init.body) {
    return fetch(input, init);
  }
  const send = mode === "probe" ? probeFetch : fetch;
  const match = matchRoute(input);
  if (!match) return send(input, init);
  const { id, route, relay, suffix } = match;
  try {
    const response = await send(input, init);
    // 反向代理与 CDN 返回的源站不可达；业务错误沿原路径返回。
    if (![502, 503, 504, 520, 521, 522, 523, 524, 525, 526, 530].includes(response.status)) return response;
    if (routes.get(id) !== route || init.signal?.aborted) return response;
    void response.body?.cancel().catch(() => {});
  } catch (error) {
    if (init.signal?.aborted || routes.get(id) !== route ||
        (!(error instanceof TypeError) && (error as Error)?.name !== "TimeoutError")) throw error;
  }
  const headers = new Headers(init.headers);
  headers.delete("If-None-Match");
  const alternate = (relay ? route.direct : route.relay) + suffix;
  const result = await send(alternate, { ...init, headers });
  if (result.ok && !init.signal?.aborted) select(id, route, !relay);
  return result;
}

// 仅供可重放的分块传输使用。一次传输内记住可用线路，不改变其他会话。
export function transferRoutes(url: string): string[] {
  const match = matchRoute(url);
  if (!match) return [url];
  const { route, relay, suffix } = match;
  return [url, (relay ? route.direct : route.relay) + suffix];
}
