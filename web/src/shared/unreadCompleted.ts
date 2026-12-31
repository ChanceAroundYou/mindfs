const LEGACY_V1_KEY = "mindfs.unreadCompleted";
const LEGACY_V2_KEY = "mindfs.unreadCompleted.v2";
const KEY = "mindfs.unreadCompleted.v3";

/** 完成提示只保留 6 小时：超时自动消失，与服务端完成账本 TTL 一致。 */
export const UNREAD_COMPLETION_TTL_MS = 6 * 60 * 60 * 1000;

/**
 * 「完成未读」的键必须带节点与项目：同名项目/同名会话键在不同节点上是不同的会话，
 * 只按 sessionKey 存会让 A 节点的完成点亮 B 节点的同名会话（跨节点误标）。
 */
export function unreadKey(nodeId: string, rootId: string, sessionKey: string): string {
  return `${String(nodeId || "").trim()}::${String(rootId || "").trim()}::${String(sessionKey || "").trim()}`;
}

/** 会话项的键：_nodeId / root_id / key 三者取齐，与 unreadKey 同一形状。 */
export function unreadKeyOfSession(session: any, fallbackRootId = ""): string {
  const nodeId = String(session?._nodeId || "").trim();
  const rootId = String(session?.root_id || fallbackRootId || "").trim();
  const sessionKey = String(session?.key || session?.session_key || "").trim();
  if (!sessionKey) return "";
  return unreadKey(nodeId, rootId, sessionKey);
}

type UnreadMap = Record<string, number>;

function readMap(): UnreadMap {
  try {
    const raw = localStorage.getItem(KEY);
    if (!raw) return {};
    const parsed = JSON.parse(raw);
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) return {};
    const out: UnreadMap = {};
    for (const [key, value] of Object.entries(parsed as Record<string, unknown>)) {
      if (!key || typeof value !== "number" || !Number.isFinite(value)) continue;
      out[key] = value;
    }
    return out;
  } catch {
    return {};
  }
}

function pruneMap(map: UnreadMap, now: number): { map: UnreadMap; changed: boolean } {
  const cutoff = now - UNREAD_COMPLETION_TTL_MS;
  let changed = false;
  const out: UnreadMap = {};
  for (const [key, at] of Object.entries(map)) {
    if (at > cutoff) {
      out[key] = at;
    } else {
      changed = true;
    }
  }
  return { map: out, changed };
}

function read(): Set<string> {
  return new Set(Object.keys(pruneMap(readMap(), Date.now()).map));
}

function write(map: UnreadMap) {
  try { localStorage.setItem(KEY, JSON.stringify(map)); } catch {}
}

/** 读快照会顺手丢弃超过 6 小时的提示；需要把修剪写回时调用 prune。 */
function loadFresh(): UnreadMap {
  const { map, changed } = pruneMap(readMap(), Date.now());
  if (changed) write(map);
  return map;
}

const listeners = new Set<(s: Set<string>) => void>();
function notify() { const s = read(); listeners.forEach((l) => l(s)); }

export function unreadCompletedAdd(key: string, at = Date.now()) {
  if (!key) return;
  const map = loadFresh();
  map[key] = at;
  write(map);
  notify();
}

export function unreadCompletedRemove(key: string) {
  if (!key) return;
  const map = readMap();
  if (key in map) { delete map[key]; write(map); notify(); }
}

export function unreadCompletedHas(key: string): boolean {
  return !!key && read().has(key);
}

/**
 * 只撤掉「已读回执发生时不晚于它的那次完成」。
 *
 * 轮询首次连上会拉回 6 小时内的全部回执；如果另一台设备读的是同一会话的上一次完成，
 * 而本机在这之后又收到了一次新完成，直接按会话键删除会把新徽标一起吞掉。
 * 本地徽标带写入时间，服务端回执带 readAt，用时间先后区分两次完成。
 * 时间缺失/不可解析时退回无条件删除（宁可跨设备一致，也不留幽灵徽标）。
 */
export function unreadCompletedRemoveBefore(key: string, readAtMs: number) {
  if (!key) return;
  const map = readMap();
  if (!(key in map)) return;
  if (Number.isFinite(readAtMs) && map[key] > readAtMs) return;
  delete map[key];
  write(map);
  notify();
}

/** 超过 6 小时的完成提示自动消失；轮询每帧调用一次，不依赖用户先切回页面。 */
export function unreadCompletedPrune(now = Date.now()) {
  const { map, changed } = pruneMap(readMap(), now);
  if (changed) { write(map); notify(); }
}

export function unreadCompletedSubscribe(cb: (s: Set<string>) => void): () => void {
  listeners.add(cb);
  cb(read());
  const onStorage = (e: StorageEvent) => { if (e.key === KEY) cb(read()); };
  window.addEventListener("storage", onStorage);
  return () => { listeners.delete(cb); window.removeEventListener("storage", onStorage); };
}

/** v1 只按 sessionKey 存，无从推断节点/项目，直接丢弃（不迁移会把误标带过来）。 */
try { localStorage.removeItem(LEGACY_V1_KEY); } catch {}
/** v2 是无时间戳的数组：迁移时按「现在」计时，避免一升级就全部过期。 */
try {
  const legacy = localStorage.getItem(LEGACY_V2_KEY);
  if (legacy) {
    const parsed = JSON.parse(legacy);
    if (Array.isArray(parsed)) {
      const now = Date.now();
      const map = readMap();
      for (const key of parsed) {
        if (typeof key === "string" && key && !(key in map)) map[key] = now;
      }
      write(map);
    }
    localStorage.removeItem(LEGACY_V2_KEY);
  }
} catch {}
