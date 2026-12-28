import type { TimelineItem } from "../../hooks/useSessionStream";

export type Anchor = {
  id: string;
  seq: number;
  offset: number;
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
  const anchor: Anchor = { id: item.id, seq: seqOf(item), offset: hit.offset };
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

export function adjustment(el: HTMLElement, row: HTMLElement, anchor: Anchor) {
  const top = el.getBoundingClientRect().top;
  if (anchor.block !== undefined && anchor.blockOffset !== undefined) {
    const part = row.querySelectorAll(blocks)[anchor.block];
    if (part) return part.getBoundingClientRect().top - top - anchor.blockOffset;
  }
  const rect = row.getBoundingClientRect();
  return rect.top - top - Math.max(anchor.offset, 1 - rect.height);
}
