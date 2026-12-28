import type { Session } from "../shared/sessionTypes";
import { getAppSteerConfirmations, mergeSteerHistory } from "../services/session/sessionSteerResult";

// A window owns revisions of the rows it returns. Retain older pages, and
// reconcile in-turn confirmations that raced this particular snapshot.
export function sessionHistoryBlocks(cacheKey: string, incoming: Session, cached?: Session) {
  const rows = incoming.exchanges || [];
  const blocks = { ...cached?.blocks, ...incoming.blocks };
  for (const row of rows) {
    if (!row.seq || incoming.blocks?.[row.seq]) continue;
    if (blocks[row.seq]?.some(b => b.steer_queue_id && (row.role !== "user" || b.mindfs_id !== row.mindfs_id))) {
      delete blocks[row.seq];
    }
  }
  return mergeSteerHistory(blocks, rows, cached?.blocks || {}, cached?.exchanges || [], getAppSteerConfirmations(cacheKey));
}
