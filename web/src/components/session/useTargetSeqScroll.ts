import { useLayoutEffect, useRef, type MutableRefObject, type RefObject } from "react";
import { getSessionWindow, SESSION_WINDOW_SIZE, type SessionWindowMeta } from "../../services/session";
import type { TimelineItem } from "../../hooks/useSessionStream";
import type { SessionViewerProps } from "./sessionViewerTypes";
import type { TimelineNavigation } from "./useSessionTimelineVirtualizer";
import type { useSessionWindowApply } from "./useSessionWindowApply";
import { adjustment, capture, locateReadingAnchor, readAnchor, rowElement, saveAnchor, seqOf, type Anchor } from "./readingAnchor";
import { probeReadingAnchor, readingLimit } from "./readingWindow";
import { distanceFromBottom, STICK_REARM_PX } from "../common/scrollToBottom";

type Context = Pick<SessionViewerProps, "rootId" | "targetSeq" | "targetSeqRequestKey" | "externalHistory" | "loading"> & {
  identity: string;
  sessionKey: string | null;
  sessionNodeId?: string;
  timeline: TimelineItem[];
  windowMeta: SessionWindowMeta;
  activeScrollRef: RefObject<HTMLDivElement | null>;
  targetSeqScrollKeyRef: MutableRefObject<string>;
  shouldStickToBottomRef: MutableRefObject<boolean>;
  navigating: MutableRefObject<boolean>;
  ready: boolean;
  isPrependingRef: MutableRefObject<boolean>;
  navigation: TimelineNavigation;
  applyWindow: ReturnType<typeof useSessionWindowApply>;
};

type Goal = { kind: "restore"; anchor: Anchor } | { kind: "turn"; anchor: Anchor } | { kind: "search"; seq: number };
const consumedSearches = new Set<string>();
const frame = () => new Promise<void>(resolve => requestAnimationFrame(() => resolve()));

function locate(rows: TimelineItem[], goal: Goal) {
  if (goal.kind === "search") return rows.findIndex(item => seqOf(item) === goal.seq);
  let index = goal.kind === "restore" ? locateReadingAnchor(rows, goal.anchor) : rows.findIndex(item => item.id === goal.anchor.id);
  if (goal.kind === "turn") {
    while (index >= 0 && rows[index].type !== "user_text") index--;
  }
  return index;
}

// One owner for restoration, explicit navigation and history reads. Keep a
// contiguous tail so the existing latest button always has a real destination.
export function useTargetSeqScroll(ctx: Context) {
  const { identity, activeScrollRef, navigating, shouldStickToBottomRef, targetSeqScrollKeyRef } = ctx;
  const visible = ctx.externalHistory?.visible !== false;
  const current = useRef(ctx);
  useLayoutEffect(() => { current.current = ctx; });
  const generation = useRef(0);
  const preserveSaved = useRef(false);
  const activeGoal = useRef<Goal["kind"] | null>(null);
  const baseline = useRef<Anchor | undefined>(undefined);
  const conflicted = useRef(false);
  const writeAnchor = (value?: Anchor) => {
    if (conflicted.current) return;
    if (JSON.stringify(readAnchor(identity)) !== JSON.stringify(baseline.current)) {
      conflicted.current = true;
      return;
    }
    saveAnchor(identity, value);
    baseline.current = value;
  };
  const restoreVisibility = useRef<(() => void) | null>(null);
  const cancelNavigation = () => {
    generation.current++;
    restoreVisibility.current?.();
    restoreVisibility.current = null;
    preserveSaved.current = false;
    navigating.current = false;
    activeGoal.current = null;
  };

  const cancelTargetSeqScroll = () => {
    baseline.current = readAnchor(identity);
    conflicted.current = false;
    cancelNavigation();
  };

  async function navigate(goal: Goal, searchKey?: string) {
    const el = activeScrollRef.current;
    if (!el) return;
    const token = ++generation.current;
    activeGoal.current = goal.kind;
    const valid = () => generation.current === token && el.isConnected;
    restoreVisibility.current?.();
    restoreVisibility.current = null;
    if (goal.kind === "restore") {
      el.setAttribute("data-restoring-reading", "");
      restoreVisibility.current = () => el.removeAttribute("data-restoring-reading");
    } else preserveSaved.current = false;
    // Limit stalls, not the number of pages a reader can return to.
    let deadline = Date.now() + (goal.kind === "restore" ? 2000 : 10000);
    const progress = () => {
      if (goal.kind === "restore") deadline = Date.now() + 2000;
    };
    const bounded = <T,>(promise: Promise<T>) => new Promise<T>((resolve, reject) => {
      const timer = window.setTimeout(() => reject(new Error("navigation timeout")), Math.max(0, deadline - Date.now()));
      promise.then(value => { clearTimeout(timer); resolve(value); }, error => { clearTimeout(timer); reject(error); });
    });
    // Capture the visible content before a prepend or a virtual reveal changes
    // its pixel position. A newly mounted, unpainted session starts at its tail.
    const fresh = goal.kind === "restore" && (!current.current.ready || !el.scrollTop);
    const atTail = fresh || distanceFromBottom(el) <= STICK_REARM_PX;
    const origin = atTail ? undefined : capture(el, current.current.timeline);
    const originalTop = el.scrollTop;
    let moved = false;
    let landed = false;
    let expired = false;
    navigating.current = true;
    shouldStickToBottomRef.current = false;
    const keepPosition = async () => {
      if (goal.kind === "restore") {
        if (expired) writeAnchor();
        else preserveSaved.current = true;
      }
      shouldStickToBottomRef.current = atTail;
      if (!moved && !fresh) return;
      if (atTail) {
        el.scrollTop = el.scrollHeight;
        return;
      }
      if (origin) {
        let measured = false;
        for (let attempt = 0; attempt < 12 && valid(); attempt++) {
          const { timeline, navigation } = current.current;
          const index = locateReadingAnchor(timeline, origin);
          if (index < 0) break;
          const wrapper = el.querySelector<HTMLElement>(`[data-reading-index="${index}"]`);
          const row = wrapper && rowElement(wrapper);
          if (row) {
            measured = true;
            const delta = adjustment(el, row, origin);
            if (Math.abs(delta) < 1) return;
            el.scrollTop += delta;
          } else if (!attempt && navigation?.virtualized) navigation.reveal(index);
          await frame();
        }
        if (!valid() || measured) return;
      }
      el.scrollTop = originalTop;
    };
    try {
      // Wait for the initial tail and for React to commit each page before
      // reading its cursor. A gesture invalidates the token even during I/O.
      await bounded(frame());
      if (!valid()) return;
      if (searchKey) {
        consumedSearches.add(searchKey);
        if (consumedSearches.size > 500) consumedSearches.delete(consumedSearches.values().next().value!);
        targetSeqScrollKeyRef.current = searchKey;
      }
      let probed = false;
      let previousCursor = "";
      let waitingForTail = true;
      while (valid()) {
        const { timeline, navigation, externalHistory, windowMeta, ready, isPrependingRef, loading } = current.current;
        if (Date.now() >= deadline) throw new Error("navigation timeout");
        if (!el.clientHeight || !ready || isPrependingRef.current || (!timeline.length && (loading || goal.kind === "restore"))) {
          await bounded(frame());
          continue;
        }
        if (waitingForTail) {
          waitingForTail = false;
          progress();
        }
        const index = locate(timeline, goal);
        if (index < 0) {
          const seq = goal.kind === "search" ? goal.seq : goal.anchor.seq;
          // A stale transient row has no historical address. Fetching older
          // windows one by one would display every page back to the beginning.
          if (goal.kind === "restore" && (!Number.isSafeInteger(seq) || seq <= 0)) {
            expired = true;
            return;
          }
          if (goal.kind === "restore" && !externalHistory && !probed && ctx.sessionKey && windowMeta.minSeq - seq > 32) {
            probed = true;
            const result = await bounded(probeReadingAnchor(ctx.rootId || "", ctx.sessionKey, ctx.sessionNodeId, goal.anchor));
            if (!valid()) return;
            if (result === "missing") { expired = true; return; }
            if (result === "retry") return;
          }
          const older = externalHistory ? externalHistory.olderCursor :
            windowMeta.hasMore && windowMeta.minSeq > 0 ? String(windowMeta.minSeq) : "";
          const needEarlier = goal.kind === "turn" ||
            (externalHistory ? seq < Number(older) * 2 : seq < windowMeta.minSeq);
          if (older && needEarlier) {
            if (externalHistory && (!Number.isFinite(Number(older)) || (previousCursor && Number(older) > Number(previousCursor)))) {
              return;
            }
            if (older === previousCursor || (externalHistory && !externalHistory.loadOlder)) {
              await bounded(frame());
              continue;
            }
            if (previousCursor) progress();
            previousCursor = older;
            if (externalHistory) {
              moved = true;
              const loaded = await bounded(externalHistory.loadOlder!());
              if (!valid()) return;
              if (loaded === false) return;
            } else if (ctx.sessionKey) {
              // Do not paint each intermediate page while walking back to
              // a deep anchor. Commit the continuous batch in a single render.
              const pages = [];
              let beforeSeq = windowMeta.minSeq;
              let previous: SessionWindowMeta | undefined;
              while (valid()) {
                const page = await bounded(getSessionWindow(ctx.rootId || "", ctx.sessionKey, {
                  beforeSeq, limit: goal.kind === "turn" ? SESSION_WINDOW_SIZE : readingLimit(beforeSeq, seq, previous), nodeId: ctx.sessionNodeId,
                }));
                if (!valid()) return;
                if (!page || !page.meta.minSeq || page.meta.minSeq >= beforeSeq) {
                  return;
                }
                pages.push(page);
                previous = page.meta;
                progress();
                beforeSeq = page.meta.minSeq;
                if (!page.meta.hasMore || (goal.kind === "turn"
                  ? page.session.exchanges?.some((row: {role?: string}) => row.role === "user")
                  : beforeSeq <= seq)) break;
              }
              moved = true;
              for (const page of pages) {
                current.current.applyWindow({ session: page.session, meta: {
                  ...page.meta, maxSeq: current.current.windowMeta.maxSeq,
                } }, { keepOlder: true });
              }
            }
            await bounded(frame());
            continue;
          }
          // A failed tail read can leave a non-empty but truncated cache.
          expired = !!externalHistory || windowMeta.minSeq > 0;
          return;
        }
        progress();
        moved = true;
        const id = timeline[index].id;
        if (navigation?.virtualized) {
          const targetSeq = goal.kind === "search" ? goal.seq : 0;
          if (!targetSeq || !navigation.scrollToSeq(targetSeq)) navigation.reveal(index);
        }
        let stable = 0;
        for (let attempt = 0; attempt < 40 && valid(); attempt++) {
          const i = current.current.timeline.findIndex(row => row.id === id);
          const wrapper = el.querySelector<HTMLElement>(`[data-reading-index="${i}"]`);
          const row = wrapper && rowElement(wrapper);
          if (row) {
            const target = goal.kind === "turn" ? row.querySelector("[data-user-message-index]") || row : row;
            const box = target.getBoundingClientRect();
            const delta = goal.kind === "restore" && id === goal.anchor.id
              ? adjustment(el, row, goal.anchor)
              : box.top - el.getBoundingClientRect().top -
                (goal.kind === "search" ? Math.max(0, (el.clientHeight - box.height) / 2) : 8);
            const before = el.scrollTop;
            if (Math.abs(delta) > 0.5) el.scrollTop += delta;
            stable = before === el.scrollTop ? stable + 1 : 0;
            if (stable >= 5) { landed = true; return; }
          } else if (i >= 0 && attempt % 5 === 4) current.current.navigation.reveal(i);
          await bounded(frame());
        }
        return;
      }
    } catch {
      // Navigation is optional. Leave transport and session errors to their owners.
    } finally {
      if (valid() && !landed) {
        try { await keepPosition(); }
        catch { if (valid()) el.scrollTop = originalTop; }
      }
      if (valid()) {
        if (landed && goal.kind === "restore" && distanceFromBottom(el) <= el.clientHeight / 2) {
          writeAnchor();
          shouldStickToBottomRef.current = true;
          el.scrollTop = el.scrollHeight;
        }
        restoreVisibility.current?.();
        restoreVisibility.current = null;
        navigating.current = false;
        activeGoal.current = null;
        el.dispatchEvent(new Event("scroll"));
      }
    }
  }

  useLayoutEffect(() => {
    const el = activeScrollRef.current;
    if (!identity || !el || !visible) return;
    const saved = readAnchor(identity);
    baseline.current = saved;
    conflicted.current = false;
    shouldStickToBottomRef.current = !saved;
    if (saved) void navigate({ kind: "restore", anchor: saved });
    let last: Anchor | undefined;
    let timer = 0;
    const remember = () => {
      if (navigating.current || preserveSaved.current || !el.clientHeight) return;
      // Re-entry policy only. Keep the live scroll threshold at 2px so
      // even a small intentional scroll pauses following until the user returns.
      if (shouldStickToBottomRef.current || distanceFromBottom(el) <= el.clientHeight / 2) {
        last = undefined;
        writeAnchor();
      } else {
        last = capture(el, current.current.timeline) || last;
        if (last) writeAnchor(last);
      }
    };
    const schedule = () => {
      clearTimeout(timer);
      timer = window.setTimeout(remember, 180);
    };
    // A wheel burst is one gesture. Don't parse every saved session for
    // each high-frequency trackpad event.
    let lastWheel = -Infinity;
    const wheel = (event: WheelEvent) => {
      if (Math.abs(event.deltaY) <= Math.abs(event.deltaX)) return;
      if (navigating.current || conflicted.current || event.timeStamp - lastWheel > 150) cancelTargetSeqScroll();
      lastWheel = event.timeStamp;
    };
    let touch: { x: number; y: number } | undefined;
    const touchStart = (event: TouchEvent) => {
      const point = event.touches[0];
      touch = point ? { x: point.clientX, y: point.clientY } : undefined;
    };
    const touchMove = (event: TouchEvent) => {
      const point = event.touches[0];
      if (!touch || !point) return;
      const dx = point.clientX - touch.x, dy = point.clientY - touch.y;
      if (Math.abs(dy) > Math.max(4, Math.abs(dx))) { touch = undefined; cancelTargetSeqScroll(); }
    };
    const pointerDown = (event: PointerEvent) => {
      // The scrollbar sits outside the element's client box.
      const rect = el.getBoundingClientRect();
      if (event.pointerType === "mouse" && event.clientX >= rect.left + el.clientLeft + el.clientWidth) cancelTargetSeqScroll();
    };
    const keyDown = (event: KeyboardEvent) => {
      const target = event.target as HTMLElement;
      if (target.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(target.tagName)) return;
      if (["ArrowUp", "ArrowDown", "PageUp", "PageDown", "Home", "End", " "].includes(event.key)) cancelTargetSeqScroll();
    };
    el.addEventListener("wheel", wheel, { passive: true });
    el.addEventListener("touchstart", touchStart, { passive: true });
    el.addEventListener("touchmove", touchMove, { passive: true });
    el.addEventListener("pointerdown", pointerDown, { passive: true });
    el.addEventListener("keydown", keyDown);
    el.addEventListener("scroll", schedule);
    window.addEventListener("pagehide", remember);
    return () => {
      clearTimeout(timer);
      remember();
      cancelNavigation();
      el.removeEventListener("scroll", schedule);
      window.removeEventListener("pagehide", remember);
      el.removeEventListener("wheel", wheel);
      el.removeEventListener("touchstart", touchStart);
      el.removeEventListener("touchmove", touchMove);
      el.removeEventListener("pointerdown", pointerDown);
      el.removeEventListener("keydown", keyDown);
    };
  }, [identity, visible]);

  useLayoutEffect(() => {
    const { targetSeq, targetSeqRequestKey, sessionKey } = ctx;
    if (!targetSeq) return;
    if (!visible || !sessionKey) return;
    const key = targetSeqRequestKey ? JSON.stringify([identity, targetSeqRequestKey, targetSeq]) : undefined;
    if (key && consumedSearches.has(key)) return;
    cancelTargetSeqScroll();
    void navigate({ kind: "search", seq: targetSeq }, key);
    return () => {
      if (activeGoal.current !== "search") return;
      cancelNavigation();
      const el = activeScrollRef.current;
      if (el) shouldStickToBottomRef.current = distanceFromBottom(el) <= STICK_REARM_PX;
    };
  }, [identity, ctx.targetSeq, ctx.targetSeqRequestKey, visible]);

  const jumpToCurrentTurn = () => {
    const el = activeScrollRef.current;
    if (!el) return;
    const anchor = capture(el, ctx.timeline);
    if (anchor) {
      cancelTargetSeqScroll();
      void navigate({ kind: "turn", anchor });
    }
  };
  return { cancelTargetSeqScroll, jumpToCurrentTurn };
}
