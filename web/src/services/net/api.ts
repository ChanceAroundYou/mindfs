import { fetchNodeRead } from "./nodeFailover";
import { bootstrapService } from "./bootstrap";
import { logout } from "./authGate";
import { isSameServerAsPage } from "./base";

export class APIError extends Error {
  status: number;
  payload: any;
  constructor(status: number, payload: any, fallback: string) {
    super(String(payload?.message || payload?.error || fallback));
    this.name = "APIError";
    this.status = status;
    this.payload = payload;
  }
}

// 兼容旧名：保留导出，避免一次性改动过大遗漏处崩溃
export const ProtectedAPIError = APIError;

// 不设客户端请求超时：释放 Agent 会话、fork 会话、外部会话导入、会话体检等
// 用户显式触发的长操作可能远超固定秒数，人为 deadline 会在服务端仍在干活时先判
// 失败（见 G-J / G-UI）。所有请求都交给 fetch 自身与调用方的取消语义处理。
let accountResetInFlight = false;

/**
 * 这条请求打的是不是**发这个页面的那台服务器**。
 *
 * 必需，因为 `unknown_user` 有两种含义，处理方式相反：
 *   ① 本机账户被删/被转移 —— 该登出，否则整页一直 404；
 *   ② 另一台机器上没有这个账户（账户表每台机器独立）—— **绝不能登出**，
 *      那只是那台节点不该给你看东西，本机账户还好好的。
 * 旧代码把两者都当成 ①，于是访问一个没有本账户的节点会直接把用户踢下线。
 */
function targetsPageServer(input: RequestInfo | URL): boolean {
  try {
    const raw = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
    return isSameServerAsPage(raw);
  } catch {
    return false;
  }
}

/**
 * 服务端说「这个账户不存在」。
 *
 * 只有**当前服务器**说这话才代表账户真没了（见 targetsPageServer）。
 * 跨机器的那份不是错误，是「该节点没有你的账户」——交给调用方按节点展示。
 */
function handleAccountGone(status: number, payload: any, input: RequestInfo | URL): void {
  if (status !== 404 || accountResetInFlight) {
    return;
  }
  const code = String(payload?.error || "");
  if (!code.startsWith("unknown_user")) {
    return;
  }
  // 别的节点没有这个账户：不动登录态，也不重载页面
  if (!targetsPageServer(input)) {
    return;
  }
  accountResetInFlight = true;
  logout();
  if (typeof window !== "undefined") {
    window.location.reload();
  }
}

export async function fetchJSON<T>(input: RequestInfo | URL, init: RequestInit = {}): Promise<T> {
  const response = await fetch(input, init);
  const payload = await response.json().catch(() => ({} as any));
  if (!response.ok) {
    handleAccountGone(response.status, payload, input);
    throw new APIError(response.status, payload, `request failed: ${response.status}`);
  }
  return payload as T;
}

export async function fetchMaybeJSON<T>(input: RequestInfo | URL, init: RequestInit = {}): Promise<T | null> {
  const response = await fetch(input, init);
  if (response.status === 204 || response.status === 304) return null as T;
  const payload = await response.json().catch(() => ({} as any));
  if (!response.ok) {
    handleAccountGone(response.status, payload, input);
    throw new APIError(response.status, payload, `request failed: ${response.status}`);
  }
  return payload as T;
}

export function protectedAPIReady(): boolean {
  return bootstrapService.canUseProtectedAPI();
}

export async function protectedFetch(input: RequestInfo | URL, init: RequestInit = {}): Promise<Response> {
  if (!protectedAPIReady()) {
    throw new Error("api_not_ready");
  }
  return fetchNodeRead(input, init);
}

// 条件请求（ETag / 304）的客户端半边。
//
// 服务端的 respondJSONList 会给列表类端点带 ETag，内容没变时回 304 ——
// 手机端最省的传输是零字节。这里负责带上 If-None-Match 并在 304 时复用上次的解析结果。
//
// 两张表按**完整 URL** 缓存（含 `user=` 与 nodeId），所以不同账户、不同节点不会串。
// 只有真发过 ETag 的端点才会写进来；其余端点没有 ETag，自然永远不进表。
//
// 上限 64：带 ETag 的端点从 3 个扩到 10 个（/api/sessions、?multi_root、tasks/overview、
// agents、git/status、tree、tasks、replying-sessions、**单会话详情**），
// 其中几个的 URL 带会变的查询参数（tree 的 dir=、tasks 的过滤器、会话详情的
// latest= / seq=），URL 空间比原先大一个量级，
// 16 条会把 /api/sessions(111KB) 这类高频条目挤出去，反而白白丢掉命中。
// 但**仍然有界** —— git 缓存无上限正是当初崩溃的一个来源（见上游定制清单 G-AH），
// 表撑大是治「条目不够」，不是治「随便缓存」：再加端点就该重新算这个数，而不是随手调大。
//
// 注意 304 的 `response.ok` 是 **false**：必须在错误检查之前返回，否则会被当成请求失败。
const conditionalRequestMax = 64;
// 条目数管不住内存，所以再加一条**字节预算**。
//
// 起因：`/api/sessions/{key}?latest=20` 的一次回包就是 **1.14 MB**（窗口化尾部拉取，
// 实测 ~1.7 秒一次），64 条这种能把标签页直接撑爆 —— 而标签页崩溃正是这一轮要修的症状。
// 记账用原始文本长度，LRU 淘汰到预算内：
// 轮询同一个 URL 靠的就是**最近那条**留住，所以最坏情况也只是老会话出局，
// 当前看的那个始终能拿 304。
//
// 注意淘汰必须把 ETag 和载荷一起删 —— 只删载荷会留下「304 但拿不出内容」的悬空条目，
// 那正是下面 `conditional cache miss` 的分支，调用方会重试，等于白跑一次。
const conditionalRequestBytesMax = 6 * 1024 * 1024;
const conditionalETagByURL = new Map<string, string>();
const conditionalPayloadByURL = new Map<string, any>();
const conditionalBytesByURL = new Map<string, number>();
let conditionalPayloadBytes = 0;

function rememberConditionalResponse(url: string, etag: string, payload: any, bytes: number): void {
  // 同一 URL 重复写入不能重复计账 —— 先撤掉旧的。
  forgetConditionalResponse(url);
  conditionalETagByURL.set(url, etag);
  conditionalPayloadByURL.set(url, payload);
  conditionalBytesByURL.set(url, bytes);
  conditionalPayloadBytes += bytes;
  while (
    conditionalPayloadByURL.size > 0 &&
    (conditionalPayloadByURL.size > conditionalRequestMax ||
      conditionalPayloadBytes > conditionalRequestBytesMax)
  ) {
    const oldest = conditionalPayloadByURL.keys().next();
    if (oldest.done || oldest.value === undefined) break;
    // 单个条目自己就超预算时也会被淘汰：宁可那一个大端点拿不到 304，
    // 也不让「预算」变成一句空话（少传一份全量，好过把标签页撑爆）。
    forgetConditionalResponse(oldest.value);
  }
}

function forgetConditionalResponse(url: string): void {
  const bytes = conditionalBytesByURL.get(url);
  if (bytes !== undefined) {
    conditionalPayloadBytes -= bytes;
    conditionalBytesByURL.delete(url);
  }
  conditionalETagByURL.delete(url);
  conditionalPayloadByURL.delete(url);
}

export async function protectedJSON<T>(
  input: RequestInfo | URL,
  init: RequestInit = {},
  mode: "normal" | "probe" = "normal",
): Promise<T> {
  if (!protectedAPIReady()) {
    throw new Error("api_not_ready");
  }
  const url = String(input);
  const method = String(init.method || "GET").toUpperCase();
  const cacheable = method === "GET";

  let requestInit = init;
  if (cacheable) {
    const known = conditionalETagByURL.get(url);
    if (known) {
      const headers = new Headers(init.headers as HeadersInit | undefined);
      headers.set("If-None-Match", known);
      requestInit = { ...init, headers };
    }
  }

  const response = await fetchNodeRead(input, requestInit, mode);

  if (cacheable && response.status === 304) {
    const cached = conditionalPayloadByURL.get(url);
    if (cached !== undefined) {
      return cached as T;
    }
    // 缓存被淘汰掉了但服务端以为我们有 —— 让它当正常失败，调用方会重试。
    throw new APIError(response.status, {}, "conditional cache miss");
  }

  const text = await response.text();
  let payload: any;
  try {
    payload = JSON.parse(text);
  } catch {
    payload = {};
  }
  if (!response.ok) {
    // 和其它两个 helper 一致：本机账户被删时也要登出，否则整页卡在 404。
    // （这条以前漏了，而 /api/dirs 正是走它。）
    handleAccountGone(response.status, payload, input);
    throw new APIError(response.status, payload, `request failed: ${response.status}`);
  }

  if (cacheable) {
    const etag = response.headers.get("ETag");
    if (etag) {
      rememberConditionalResponse(url, etag, payload, text.length);
    } else {
      // 端点没发 ETag：清掉可能残留的旧条目（连同它的字节账），别拿过期的 ETag 打下次请求。
      forgetConditionalResponse(url);
    }
  }
  return payload as T;
}

const NODE_RETRY_DELAYS_MS = [400, 1200];

// 每个节点按域名直连，域名可能同时挂着多个 A 记录（实测：其中一个网卡离线后地址仍被广播，
// 浏览器撞上去要等好几秒才回退）。单次失败会让该节点的项目/会话整块缺席，而重拉只在
// WS 重连或用户操作时才发生——实测能长时间不恢复。这里对同一节点补几次重试，
// 让浏览器重新建连、重新挑地址；服务端明确回 4xx 时不重试。
//
// 每次尝试没有客户端超时；失败后仍按上面的延迟补两次重试，服务端明确回 4xx 时不重试。
export async function withNodeRetry<T>(run: () => Promise<T>): Promise<T> {
  for (let attempt = 0; ; attempt++) {
    try {
      return await run();
    } catch (err) {
      const retryable =
        err instanceof APIError
          ? err.status >= 500
          : String((err as Error)?.message || "") !== "api_not_ready";
      if (!retryable || attempt >= NODE_RETRY_DELAYS_MS.length) throw err;
      await new Promise((resolve) => setTimeout(resolve, NODE_RETRY_DELAYS_MS[attempt]));
    }
  }
}
