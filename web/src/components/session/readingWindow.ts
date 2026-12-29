import { getSessionWindow, SESSION_WINDOW_SIZE } from "../../services/session";
import { buildBaseTimeline } from "../../hooks/sessionTimeline";
import type { Anchor } from "./readingAnchor";

// Query just the exchange at the saved address. Never merge this disjoint
// probe into the tail: doing so makes the gap look like continuous history.
export async function probeReadingAnchor(root: string, key: string, node: string | undefined, anchor: Anchor) {
  const page = await getSessionWindow(root, key, { beforeSeq: anchor.seq + 1, limit: 1, nodeId: node });
  if (!page || !Array.isArray(page.session?.exchanges)) return "retry";
  const row = page.session.exchanges.at(-1);
  if (!row || row.seq < anchor.seq) return "missing";
  if (row.seq !== anchor.seq) return "retry";
  // A populated user message owns exactly one stable row. Assistant exchanges
  // also depend on auxiliary tool/block reads, so a missing tool is inconclusive.
  if (row.role === "user") {
    const [user] = buildBaseTimeline([row], {}, page.session.blocks || {});
    if (user?.type === "user_text" && user.id !== (anchor.motherId ?? anchor.id)) return "missing";
  }
  return "present";
}

export function readingLimit(beforeSeq: number, seq: number, previous?: {
  minSeq: number; maxSeq: number; truncated?: boolean;
}) {
  const distance = beforeSeq - seq;
  if (distance <= 32) return SESSION_WINDOW_SIZE;
  // The server trims the oldest exchanges to fit its block budget. Avoid
  // repeatedly reading an oversized window on tool-heavy turns.
  const capacity = previous?.truncated ? 2 * (previous.maxSeq - previous.minSeq + 1) : 128;
  return Math.max(SESSION_WINDOW_SIZE, Math.min(distance, capacity, 128));
}
