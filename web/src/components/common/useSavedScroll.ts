import { useCallback, useLayoutEffect, useRef } from "react";

const positions = new Map<string, number>();

/** Keep a scroll position across unmounts and asynchronous content loading. */
export function useSavedScroll(key?: string) {
  const ref = useRef<HTMLDivElement>(null);
  const pending = useRef<number | null>(null);
  const restore = useCallback(() => {
    const el = ref.current;
    const target = pending.current;
    if (!el || target === null) return;
    el.scrollTop = target;
    if (el.scrollHeight - el.clientHeight >= target) pending.current = null;
  }, []);
  useLayoutEffect(() => {
    const el = ref.current;
    if (!el || !key) return;
    pending.current = positions.get(key) ?? null;
    restore();
    const observer = new ResizeObserver(restore);
    const cancelPending = () => { pending.current = null; };
    el.addEventListener("wheel", cancelPending, { passive: true });
    el.addEventListener("touchstart", cancelPending, { passive: true });
    el.addEventListener("pointerdown", cancelPending, { passive: true });
    observer.observe(el);
    Array.from(el.children).forEach(child => observer.observe(child));
    return () => {
      if (pending.current === null) positions.set(key, el.scrollTop);
      observer.disconnect();
      el.removeEventListener("wheel", cancelPending);
      el.removeEventListener("touchstart", cancelPending);
      el.removeEventListener("pointerdown", cancelPending);
    };
  }, [key, restore]);
  const onScroll = useCallback(() => {
    if (key && pending.current === null && ref.current) positions.set(key, ref.current.scrollTop);
  }, [key]);
  return { ref, onScroll, restore };
}
