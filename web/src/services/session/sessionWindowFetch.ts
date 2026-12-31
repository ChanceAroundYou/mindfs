import { currentActivityRevision } from "../../shared/streamActivity";
import { appURL } from "../net/base";
import { getRootNodeId } from "../net/rootNode";
import { protectedJSON } from "../net/api";
import { currentUser } from "../net/authGate";
import type { Session, SessionWindow, SessionWindowMeta, SessionWindowOptions } from "./sessionTypes";

// 会话窗口拉取（方案 B）+ in-flight 去重（G-AT ①）。
//
// 从 sessionService.ts 抽出（2026-10-15）：类里只剩薄转发，调用方零改动。
// before_seq/limit 取历史窗口，latest 取尾部窗口；互斥由后端校验。
// 响应兼容顶层 `window_meta` 或嵌入 `session.window_meta`。
//
// CUSTOM(G-AT): 上游没有这层去重，同一次打开会话的两个并发调用会把几百 KB 的
// 窗口载荷各传一遍（实测每个 sessionKey 在 ?latest=N 日志里恰好出现两次）。
// in-flight 去重：同参数的并发窗口拉取合并成一次请求。
// 键含 nodeId —— 同名项目跨节点是两个不同的请求，不能互相顶掉。
// 在途表在 finally 里删，所以结算后再调用仍会重新发（去重不是缓存）。
const windowActivityRevision = new WeakMap<SessionWindow, number>();
export function windowRequestActivityRevision(window: SessionWindow): number | undefined {
  return windowActivityRevision.get(window);
}
type ReconnectRead = {
  opening: Opening | undefined;
  revision: number | undefined;
  promise: Promise<SessionWindow | null>;
};
const reconnectWindows = new WeakMap<object, Map<string, ReconnectRead>>();
const windowInflight = new Map<string, Promise<SessionWindow | null>>();

// CUSTOM(G-JU): in-flight 去重救不了**先后**发生的两个调用。
//
// 打开会话时有两个独立加载者：App 的 restoreActiveSession 先拉尾部窗口、await 完才
// 把会话塞进缓存并挂载 SessionViewer；SessionViewer 的 init effect 再拉一次同参数的
// 窗口。它们是顺序的，所以在途表里永远只剩后者 —— 实测同一次打开里
// `?latest=8` 在服务端日志中出现两次（真机跨节点时两次都是 815 KB 实体传输）。
//
// 结算后短暂可复用 —— **必须由调用方显式请求**（`opts.reuseWithinMs`），默认关闭。
// 这不是缓存：`getSessionWindow` 的默认契约仍是「每次重新发」，否则「切回来/翻页」
// 会拿到旧快照，那正是 session-window-dedup 守卫测试钉住的边界。只有「打开会话」
// 这条明确接受快照的路径才显式放行，用来合流先后发生的两次加载。
const windowSettled = new Map<string, { at: number; value: SessionWindow | null }>();
const MAX_SETTLED_WINDOWS = 32;
const MAX_SETTLED_AGE_MS = 30_000;

function pruneSettled(now: number) {
  for (const [key, entry] of windowSettled) {
    if (now - entry.at >= MAX_SETTLED_AGE_MS) windowSettled.delete(key);
  }
  while (windowSettled.size > MAX_SETTLED_WINDOWS) {
    windowSettled.delete(windowSettled.keys().next().value!);
  }
}

// One foreground selection, shared only by its opening readers. A new
// selection (including A → B → A) has a new generation even within 2 s.
type Opening = {
  identity: string;
  key?: string;
  revision: number;
  readers: Set<string>;
  result?: SessionWindow;
  // Only an interrupted restore may inherit this exact selection's refresh.
  refresh?: Promise<SessionWindow | null>;
  listeners: Set<() => void>;
};
let opening: Opening | undefined;
function identity(root: string, session: string, node?: string) {
  const user = currentUser();
  return JSON.stringify([user?.id, user?.username, root, session, node || ""]);
}

export function clearSessionWindowCache(root: string, session: string, node?: string): void {
  const user = currentUser();
  const resolvedNode = node || getRootNodeId(root) || "";
  for (const cache of [windowInflight, windowSettled]) {
    for (const key of cache.keys()) {
      try {
        const parts = JSON.parse(key) as unknown[];
        if (parts[0] === (user?.id || "") && parts[1] === (user?.username || "") &&
            parts[2] === resolvedNode && parts[3] === root && parts[4] === session) {
          cache.delete(key);
        }
      } catch {
        // Keep unrelated entries if an internal key format is ever changed.
      }
    }
  }
  if (opening?.identity === identity(root, session, resolvedNode)) {
    opening.revision++;
    opening.result = undefined;
    opening.refresh = undefined;
    opening.key = undefined;
    opening.readers.clear();
  }
}

export function beginWindowSelection(root: string, session: string, node?: string) {
  const previous = opening;
  opening = { identity: identity(root, session, node || getRootNodeId(root)), revision: 0, readers: new Set(), listeners: new Set() };
  if (previous) for (const listener of previous.listeners) listener();
  return opening;
}

export function windowSelection(root: string, session: string, node?: string) {
  return opening?.identity === identity(root, session, node || getRootNodeId(root)) ? opening : undefined;
}

export function coveredTailReset(
  payload: any, root: string, node: string | undefined, result?: SessionWindow | null,
) {
  const tail = result?.session.exchanges?.at(-1);
  return !!node && !!root && payload?.root_id === root && (payload._nodeId || payload.nodeId) === node &&
    !!payload.turn_id && tail?.mindfs_id === payload.turn_id &&
    !!result && result.meta.maxSeq > 0 && tail?.seq === result.meta.maxSeq;
}

export async function fetchSessionWindow(
  rootId: string,
  sessionKey: string,
  opts?: SessionWindowOptions,
): Promise<SessionWindow | null> {
  try {
    const nodeId = opts?.nodeId || getRootNodeId(rootId);
    const params = new URLSearchParams({ root: rootId });
    if (typeof opts?.beforeSeq === "number" && opts.beforeSeq > 0) {
      params.set("before_seq", String(opts.beforeSeq));
    }
    if (typeof opts?.latest === "number" && opts.latest > 0) {
      params.set("latest", String(opts.latest));
    }
    const limit = Number(opts?.limit || 0);
    if (limit > 0) {
      params.set("limit", String(limit));
    }
    const user = currentUser();
    const url = appURL(`/api/sessions/${encodeURIComponent(sessionKey)}`, params, nodeId);
    const inflightKey = JSON.stringify([
      user?.id || "", user?.username || "", nodeId || "", rootId, sessionKey, params.toString(), url,
    ]);
    const reconnect = opts?.reconnect;
    let reconnectReads = reconnect && reconnectWindows.get(reconnect);
    if (reconnect && !reconnectReads) {
      reconnectReads = new Map();
      reconnectWindows.set(reconnect, reconnectReads);
    }
    const selection = windowSelection(rootId, sessionKey, nodeId);
    const reconnectRead = reconnectReads?.get(inflightKey);
    if (reconnectRead && reconnectRead.opening === selection) {
      if (reconnectRead.revision === selection?.revision) return await reconnectRead.promise;
      // A newer manual or automatic read has already superseded this recovery.
      return await (selection?.refresh ?? null);
    }
    pruneSettled(Date.now());
    // Explicit zero is a refresh: do not join a snapshot started before the refresh.
    const forceFresh = !!reconnect || opts?.reuseWithinMs === 0;
    const reader = opts?.openReader;
    const refreshLatest = forceFresh && !!opts?.latest && !opts.beforeSeq;
    if (refreshLatest || (reader && selection && selection.key !== inflightKey)) {
      windowSettled.delete(inflightKey);
      windowInflight.delete(inflightKey);
      if (selection) {
        if (refreshLatest || selection.key) selection.revision++;
        selection.key = inflightKey;
        selection.result = undefined;
        selection.refresh = undefined;
        selection.readers.clear();
      }
    }
    if (reader && selection && !forceFresh) {
      const first = !selection.readers.has(reader);
      selection.readers.add(reader);
      if (first && selection.result) return selection.result;
    }
    const existing = forceFresh ? undefined : windowInflight.get(inflightKey);
    if (existing) {
      return existing;
    }
    const reuseWithinMs = Number(opts?.reuseWithinMs || 0);
    if (reuseWithinMs > 0) {
      const settled = windowSettled.get(inflightKey);
      if (settled && Date.now() - settled.at < reuseWithinMs) {
        return settled.value;
      }
    }
    const revision = selection?.revision;
    const activityRevision = currentActivityRevision();
    const promise = (async (): Promise<SessionWindow | null> => {
      const raw = await protectedJSON<any>(url);
      // Check before resolving the shared promise so joiners also discard a superseded response.
      if (selection && (windowSelection(rootId, sessionKey, nodeId) !== selection ||
          selection.revision !== revision)) return null;
      const session = (raw?.session as Session | any) || (raw as Session | any);
      const meta = (raw?.window_meta || session?.window_meta) as SessionWindowMeta;
      if (!meta) {
        console.error("[Session] getSessionWindow: missing window_meta", raw);
        return null;
      }
      const result = { session, meta, raw };
      windowActivityRevision.set(result, activityRevision);
      return result;
    })();
    if (selection && refreshLatest) {
      selection.refresh = promise.catch(() => null);
      for (const listener of selection.listeners) listener();
    }
    reconnectReads?.set(inflightKey, { opening: selection, revision, promise });
    windowInflight.set(inflightKey, promise);
    try {
      const value = await promise;
      if (selection && (opening !== selection || windowInflight.get(inflightKey) !== promise)) return null;
      if (selection && reader && value && selection.key === inflightKey) selection.result = value;
      // 只记成功结果：失败要能立刻重试，不能被这层「短期复用」当成答案。
      if (value && reuseWithinMs > 0 && windowInflight.get(inflightKey) === promise) {
        windowSettled.delete(inflightKey);
        windowSettled.set(inflightKey, { at: Date.now(), value });
        pruneSettled(Date.now());
      }
      return value;
    } finally {
      if (windowInflight.get(inflightKey) === promise) windowInflight.delete(inflightKey);
    }
  } catch (err) {
    console.error("[Session] Failed to get session window:", err);
    return null;
  }
}
