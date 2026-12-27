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
    const inflightKey = JSON.stringify([user?.id || "", user?.username || "", nodeId || "", params.toString(), url]);
    pruneSettled(Date.now());
    // Explicit zero is a refresh: do not join a snapshot started before the refresh.
    const forceFresh = opts?.reuseWithinMs === 0;
    if (forceFresh) windowSettled.delete(inflightKey);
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
    const promise = (async (): Promise<SessionWindow | null> => {
      const raw = await protectedJSON<any>(url);
      const session = (raw?.session as Session | any) || (raw as Session | any);
      const meta = (raw?.window_meta || session?.window_meta) as SessionWindowMeta;
      if (!meta) {
        console.error("[Session] getSessionWindow: missing window_meta", raw);
        return null;
      }
      return { session, meta, raw };
    })();
    windowInflight.set(inflightKey, promise);
    try {
      const value = await promise;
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
