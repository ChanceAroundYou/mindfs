import { useCallback, useState } from "react";
import { type PendingAttachment } from "../../shared/actionBarTypes";
import { buildPendingAttachment } from "./modelUtils";

// Files cannot be persisted across refresh; keep them through component remounts in this page.
const drafts = new Map<string, PendingAttachment[]>();

export function movePendingAttachments(from: string, to: string): void {
  if (from === to) return;
  const items = drafts.get(from);
  if (!items?.length) return;
  drafts.set(to, [...(drafts.get(to) || []), ...items]);
  drafts.delete(from);
}

export function usePendingAttachments(key = "") {
  const [state, setState] = useState<{ key: string; items: PendingAttachment[] }>(() => ({ key, items: drafts.get(key) || [] }));
  const pendingAttachments = state.key === key ? state.items : drafts.get(key) || [];
  const update = useCallback((change: (items: PendingAttachment[]) => PendingAttachment[]) => {
    const items = change(drafts.get(key) || []);
    if (items.length) drafts.set(key, items); else drafts.delete(key);
    setState({ key, items });
  }, [key]);
  const appendPendingAttachments = useCallback((files: File[]) => {
    if (files.length) update((prev) => [...prev, ...files.map(buildPendingAttachment)]);
  }, [update]);
  const removePendingAttachment = useCallback((targetId: string) => {
    update((prev) => {
      const target = prev.find((item) => item.id === targetId);
      if (target?.previewUrl) URL.revokeObjectURL(target.previewUrl);
      return prev.filter((item) => item.id !== targetId);
    });
  }, [update]);
  const clearPendingAttachments = useCallback(() => {
    update((prev) => {
      prev.forEach((item) => { if (item.previewUrl) URL.revokeObjectURL(item.previewUrl); });
      return [];
    });
  }, [update]);
  return { pendingAttachments, appendPendingAttachments, removePendingAttachment, clearPendingAttachments };
}
