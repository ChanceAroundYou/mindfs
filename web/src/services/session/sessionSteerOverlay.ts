import type { QueuedUserMessage, SessionBlock, SteerStatus } from "../../shared/sessionTypes";
import { appSteerScope, mergeConfirmedSteer } from "./sessionSteerResult";

// Queue revisions replace these previews wholesale. Never write them into history:
// refusal, disconnect reconciliation and deletion must be able to remove them.
const previews = new Map<string, QueuedUserMessage[]>();
const listeners = new Set<() => void>();
export function subscribeSteerPreviews(listener: () => void) {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}
export function getSteerPreviews(key: string) {
  return previews.get(appSteerScope(key));
}
export function isSteerPreview(item: QueuedUserMessage) {
  const p = item.steer_placement;
  return !!(p && Number.isSafeInteger(p.user_seq) && p.user_seq > 0 && p.mindfs_id &&
    item.steer_state && item.steer_state !== "rejected");
}
export function updateSteerPreviews(key: string, queue: QueuedUserMessage[]) {
  const scope = appSteerScope(key);
  const items = queue.filter(isSteerPreview);
  if (!items.length && !previews.has(scope)) return;
  previews.delete(scope);
  if (items.length) previews.set(scope, items);
  if (previews.size > 128) previews.delete(previews.keys().next().value!);
  listeners.forEach(listener => listener());
}
if (typeof window !== "undefined") window.addEventListener("mindfs:logout", () => {
  previews.clear();
  listeners.forEach(listener => listener());
});

export function overlaySteers(blocks: Record<string, SessionBlock[]>,
  rows: ReadonlyArray<{ seq?: number; role?: string; mindfs_id?: string; content?: string }>,
  items?: QueuedUserMessage[]) {
  let result = blocks;
  for (const item of items || []) {
    const p = item.steer_placement;
    if (!p || !isSteerPreview(item)) continue;
    let status: SteerStatus;
    switch (item.steer_state) {
      case "sent": status = item.steer_mode === "agy_prompt" ? "agy_sent" : "sent"; break;
      case "sending": status = item.steer_mode === "tool_batch" ? "waiting_batch" : "sending"; break;
      case "unknown": case "record_failed": status = item.steer_state; break;
      default: continue;
    }
    result = mergeConfirmedSteer(result, rows, {
      rootId: "", sessionKey: "", queueId: item.id, content: item.content,
      userSeq: p.user_seq, mindfsId: p.mindfs_id, anchorTool: p.tool,
      anchorKind: p.kind, anchorOffset: p.offset, timestamp: p.timestamp || item.timestamp, status,
    });
  }
  return result;
}
