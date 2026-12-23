import { acceptCompletion } from "../shared/sessionRevision";
import type { SessionItem } from "./appSession";
import type { RealtimeEventsContext } from "./useRealtimeEventsContext";

// 先仲裁，旧帧不得触发缓存清理、熄灯或完成提示。
export function applyTurnCompletion(
  ctx: RealtimeEventsContext, node: string, root: string, key: string,
  payload: { epoch?: string; revision?: number; completion_seq?: number; updated_at?: string },
): boolean | "settle" {
  const decision = acceptCompletion(node, root, key, payload);
  if (!decision) return false;
  const at = payload?.updated_at;
  if (!at || !Number.isFinite(Date.parse(at))) return decision;
  const matches = (item: SessionItem) => (item.key || item.session_key) === key &&
    (!item.root_id || item.root_id === root) && (!node || !item._nodeId || item._nodeId === node);
  const advance = (item: SessionItem) => matches(item) && Date.parse(at) > (Date.parse(item.updated_at || "") || 0)
    ? { ...item, updated_at: at } : item;
  ctx.setters.sessionWrites?.canonicalPatch(matches, advance);
  ctx.setters.setMultiProjectSessionGroups(groups => groups.map(group => {
    if (group.rootId !== root || (node && group._nodeId && group._nodeId !== node)) return group;
    if (!group.sessions.some(matches)) return group;
    const latestSessionTime = Date.parse(group.latestSessionTime) > Date.parse(at) ? group.latestSessionTime : at;
    return { ...group, latestSessionTime, sessions: group.sessions.map(advance) };
  }));
  return decision;
}
