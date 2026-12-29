import type { TimelineItem } from "../../hooks/useSessionStream";

export type Anchor = {
  id: string;
  seq: number;
  offset: number;
  /** Stable turn identity lets transient tool rows survive regrouping. */
  turnKey?: string;
  /** Persisted user row that owns an appended instruction or a Router project tool. */
  motherId?: string;
  toolCallId?: string;
  block?: number;
  blockOffset?: number;
};

const storageKey = "mindfs.reading.v1";
const memory = new Map<string, Anchor>();
let volatile = false;
function records(): Map<string, Anchor> {
  if (volatile) return memory;
  try {
    return new Map(JSON.parse(localStorage.getItem(storageKey) || "[]"));
  } catch {
    return memory;
  }
}

export function readAnchor(key: string) {
  const saved = records().get(key);
  if (saved && typeof saved.id === "string" && Number.isFinite(saved.offset) && Number.isFinite(saved.seq)) return saved;
}

// Only stable identifiers and geometry. An absent record means follow the tail.
export function saveAnchor(key: string, value?: Anchor) {
  const saved = records();
  if (!value && !saved.has(key)) return;
  saved.delete(key);
  if (value) saved.set(key, value);
  while (saved.size > 100) saved.delete(saved.keys().next().value!);
  try {
    localStorage.setItem(storageKey, JSON.stringify([...saved]));
  } catch {
    volatile = true;
    for (const [id, anchor] of saved) memory.set(id, anchor);
  }
}

export function seqOf(item: TimelineItem) {
  return Number(("seq" in item && item.seq) || item.turnMeta?.seq || 0);
}

export function rowElement(wrapper: HTMLElement) {
  return wrapper.hasAttribute("data-index") ? wrapper : wrapper.firstElementChild as HTMLElement | null;
}

export function topRow(el: HTMLElement) {
  const top = el.getBoundingClientRect().top;
  for (const wrapper of el.querySelectorAll<HTMLElement>("[data-reading-index]")) {
    const row = rowElement(wrapper);
    if (!row) continue;
    const rect = row.getBoundingClientRect();
    if (rect.bottom > top + 1 && rect.top < top + el.clientHeight) {
      return { index: Number(wrapper.dataset.readingIndex), row, offset: rect.top - top };
    }
  }
}

const blocks = "p,pre,li,blockquote,h1,h2,h3,h4,h5,h6,tr";
export function capture(el: HTMLElement, timeline: TimelineItem[]): Anchor | undefined {
  const hit = topRow(el);
  if (!hit) return;
  const item = timeline[hit.index];
  if (!item) return;
  let address = item;
  const toolKind = item.type === "tool" ? String(item.toolCall.kind || "").toLowerCase()
    : item.type === "tool_group" ? String(item.kind || "").toLowerCase() : "";
  const isProjectTool = toolKind === "project";
  if (item.type === "user_text" && item.steerStatus) {
    // A steer is rendered between responses but stored with the original prompt.
    for (let i = hit.index - 1; i >= 0; i--) {
      const row = timeline[i];
      if (row.type !== "user_text" || row.steerStatus) continue;
      if (row.seq && item.id.startsWith(`steer:${row.seq}:`)) address = row;
      break;
    }
  } else if (isProjectTool) {
    // Router project rows carry no turnMeta. Their owner is the nearest user
    // message before any assistant response, bounded by the previous user.
    for (let i = hit.index - 1; i >= 0; i--) {
      const row = timeline[i];
      if (row.type === "assistant_text") break;
      if (row.type === "user_text") {
        if (seqOf(row) > 0) address = row;
        break;
      }
    }
  }
  const anchor: Anchor = {
    id: item.id,
    seq: seqOf(address),
    offset: hit.offset,
    turnKey: item.turnMeta?.turnKey,
    ...(address !== item ? { motherId: address.id } : {}),
    toolCallId: item.type === "tool" ? item.toolCall.callId :
      item.type === "tool_group" ? item.toolCalls[0]?.callId : undefined,
  };
  if (hit.offset < 0 && (item.type === "assistant_text" || item.type === "user_text")) {
    const top = el.getBoundingClientRect().top;
    const nodes = hit.row.querySelectorAll(blocks);
    for (let i = 0; i < nodes.length; i++) {
      const rect = nodes[i].getBoundingClientRect();
      if (rect.bottom <= top) continue;
      anchor.block = i;
      anchor.blockOffset = rect.top - top;
      break;
    }
  }
  return anchor;
}

/** Locate a saved reading position without treating a shared sequence as row identity. */
export function locateReadingAnchor(rows: TimelineItem[], anchor: Anchor): number {
  const exact = rows.findIndex(item => item.id === anchor.id &&
    (!anchor.turnKey || item.turnMeta?.turnKey === anchor.turnKey));
  if (exact >= 0) return exact;
  if (anchor.motherId) {
    const mother = rows.findIndex(item => item.type === "user_text" && item.id === anchor.motherId);
    if (mother >= 0 && anchor.toolCallId) {
      for (let i = mother + 1; i < rows.length; i++) {
        const row = rows[i];
        if (row.type === "user_text" || row.type === "assistant_text") break;
        if (row.type === "tool" && row.toolCall.callId === anchor.toolCallId) return i;
        if (row.type === "tool_group" && row.toolCalls.some(call => call.callId === anchor.toolCallId)) return i;
      }
    }
    return mother;
  }
  if (!anchor.turnKey || !anchor.toolCallId) return -1;
  // Same-turn fallback is valid only when an identifiable tool call from the
  // saved row still exists inside the newly grouped row.
  return rows.findIndex(item => {
    if (item.turnMeta?.turnKey !== anchor.turnKey) return false;
    if (item.type === "tool") return item.toolCall.callId === anchor.toolCallId;
    if (item.type === "tool_group") return item.toolCalls.some(call => call.callId === anchor.toolCallId);
    return false;
  });
}

export function adjustment(el: HTMLElement, row: HTMLElement, anchor: Anchor) {
  const top = el.getBoundingClientRect().top;
  if (anchor.block !== undefined && anchor.blockOffset !== undefined) {
    const part = row.querySelectorAll(blocks)[anchor.block];
    if (part) return part.getBoundingClientRect().top - top - anchor.blockOffset;
  }
  const rect = row.getBoundingClientRect();
  return rect.top - top - Math.max(anchor.offset, 1 - rect.height);
}
