import type { ExchangeLike } from "./sessionTimeline";
import type { SessionBlockMapLike, TimelineItem } from "./sessionBlocks";

/** Project appended user blocks into their original turn, without creating an exchange. */
export function projectSteerTimeline(items: TimelineItem[], exchanges: ExchangeLike[], blocks: SessionBlockMapLike): TimelineItem[] {
  const out = items.slice();
  for (const row of exchanges) {
    if (row.role !== "user" || !row.seq || !row.mindfs_id) continue;
    const additions = (blocks[String(row.seq)] || []).filter(block => block.steer_queue_id && block.mindfs_id === row.mindfs_id).sort((a, b) => {
      // Receipts can arrive in reverse order. Use the claim time for both
      // transient and persisted rows, including sub-millisecond handoffs.
      if (a.steer_timestamp && b.steer_timestamp) {
        const stamp = (s: string) => s.replace(/(?:\.(\d+))?Z$/, (_, ns = "") => "." + ns.padEnd(9, "0") + "Z");
        const left = stamp(a.steer_timestamp), right = stamp(b.steer_timestamp);
        if (left !== right) return left < right ? -1 : 1;
      }
      return a.pos - b.pos;
    });
    let previous = -1;
    for (const block of additions) {
      const id = `steer:${row.seq}:${row.mindfs_id}:${block.steer_queue_id}`;
      if (out.some(item => item.id === id)) continue;
      const start = out.findIndex(item => item.type === "user_text" && item.seq === row.seq);
      if (start < 0) continue;
      let end = out.findIndex((item, i) => i > start && item.type === "user_text" && !!item.seq);
      if (end < 0) end = out.length;
      let at = start;
      if (block.steer_anchor_tool) {
        const index = out.findIndex((item, i) => i > start && i < end && item.type === "tool" && item.toolCall.callId === block.steer_anchor_tool);
        if (index >= 0) at = index;
      }
      if (block.steer_anchor_kind && block.steer_anchor_offset) {
        let remaining = block.steer_anchor_offset;
        for (let i = at + 1; i < end; i++) {
          const item = out[i];
          if (item.type !== block.steer_anchor_kind) continue;
          if (remaining <= item.content.length) {
            if (remaining > 0 && remaining < item.content.length) {
              // A later correction can move the old boundary inside a surrogate pair.
              if (/^[\uDC00-\uDFFF]$/.test(item.content[remaining]) && /^[\uD800-\uDBFF]$/.test(item.content[remaining - 1])) remaining++;
              if (remaining < item.content.length) out.splice(i, 1, { ...item, content: item.content.slice(0, remaining) }, { ...item, id: `${item.id}:after:${id}`, content: item.content.slice(remaining) });
            }
            at = i;
            break;
          }
          remaining -= item.content.length;
          at = i;
        }
      }
      at = Math.max(at, previous);
      const next: TimelineItem = { id, type: "user_text", content: block.steer_status ? (block.text || "") : (block.text || "").replace(/^\n\n/, ""), timestamp: block.steer_timestamp, steerQueueId: block.steer_queue_id, steerStatus: block.steer_status || "confirmed" };
      out.splice(at + 1, 0, next);
      previous = out.indexOf(next);
    }
  }
  return out;
}
