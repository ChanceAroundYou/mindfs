import { useLayoutEffect, useRef, type MutableRefObject, type RefObject } from "react";
import { getSessionWindow, SESSION_WINDOW_SIZE, type SessionWindowMeta } from "../../services/session";
import type { TimelineItem } from "../../hooks/useSessionStream";
import type { SessionViewerProps } from "./sessionViewerTypes";
import type { TimelineNavigation } from "./useSessionTimelineVirtualizer";
import type { useSessionWindowApply } from "./useSessionWindowApply";
import { adjustment, capture, readAnchor, rowElement, saveAnchor, seqOf, type Anchor } from "./readingAnchor";
import { distanceFromBottom } from "../common/scrollToBottom";
import { useReportError } from "../../hooks/useReportError";
import { useI18n } from "../../i18n";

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
const frame = () => new Promise<void>(resolve => requestAnimationFrame(() => resolve()));

function locate(rows: TimelineItem[], goal: Goal) {
  if (goal.kind === "search") return rows.findIndex(item => seqOf(item) === goal.seq);
  let index = rows.findIndex(item => item.id === goal.anchor.id);
  if (index < 0 && goal.anchor.seq) index = rows.findIndex(item => seqOf(item) === goal.anchor.seq);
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
  const report = useReportError();
  const { t } = useI18n();
  const cancelTargetSeqScroll = () => {
    generation.current++;
    navigating.current = false;
  };

  async function navigate(goal: Goal) {
    const el = activeScrollRef.current;
    if (!el) return;
    const token = ++generation.current;
    const valid = () => generation.current === token && el.isConnected;
    navigating.current = true;
    shouldStickToBottomRef.current = false;
    const followLatest = () => {
      saveAnchor(identity);
      shouldStickToBottomRef.current = true;
      el.scrollTop = el.scrollHeight;
    };
    const missed = () => report("session.sync_failed", t("session.readingUnavailable"));
    try {
      // Wait for the initial tail and for React to commit each page before
      // reading its cursor. A gesture invalidates the token even during I/O.
      await frame();
      let previousCursor = "";
      let waits = 0;
      while (valid()) {
        const { timeline, navigation, externalHistory, windowMeta, ready, isPrependingRef, loading } = current.current;
        if (!el.clientHeight || !ready || isPrependingRef.current || (loading && !timeline.length)) {
          await frame();
          continue;
        }
        let index = locate(timeline, goal);
        if (index < 0) {
          const seq = goal.kind === "search" ? goal.seq : goal.anchor.seq;
          // A stale transient row has no historical address. Fetching older
          // windows one by one would display every page back to the beginning.
          if (goal.kind === "restore" && (!Number.isSafeInteger(seq) || seq <= 0)) {
            followLatest();
            return;
          }
          const older = externalHistory ? externalHistory.olderCursor :
            windowMeta.hasMore && windowMeta.minSeq > 0 ? String(windowMeta.minSeq) : "";
          const needEarlier = goal.kind === "turn" ||
            (externalHistory ? seq < Number(older) * 2 : seq < windowMeta.minSeq);
          if (older && needEarlier) {
            if (older === previousCursor || (externalHistory && !externalHistory.loadOlder)) {
              if (++waits > 90) { missed(); return; }
              await frame();
              continue;
            }
            previousCursor = older;
            waits = 0;
            if (externalHistory) {
              await externalHistory.loadOlder!();
            } else if (ctx.sessionKey) {
              // Do not paint each intermediate page while walking back to
              // a deep anchor. Commit the continuous batch in a single render.
              const pages = [];
              let beforeSeq = windowMeta.minSeq;
              while (valid()) {
                const page = await getSessionWindow(ctx.rootId || "", ctx.sessionKey, {
                  beforeSeq, limit: SESSION_WINDOW_SIZE, nodeId: ctx.sessionNodeId,
                });
                if (!valid()) return;
                if (!page || !page.meta.minSeq || page.meta.minSeq >= beforeSeq) { missed(); return; }
                pages.push(page);
                beforeSeq = page.meta.minSeq;
                if (!page.meta.hasMore || (goal.kind === "turn"
                  ? page.session.exchanges?.some((row: {role?: string}) => row.role === "user")
                  : beforeSeq <= seq)) break;
              }
              for (const page of pages) {
                current.current.applyWindow({ session: page.session, meta: {
                  ...page.meta, maxSeq: current.current.windowMeta.maxSeq,
                } }, { keepOlder: true });
              }
            }
            await frame();
            continue;
          }
          missed();
          if (goal.kind !== "restore" || !timeline.length || !seq) return;
          index = timeline.findIndex(row => seqOf(row) >= seq);
          if (index < 0) index = timeline.length - 1;
        }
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
            if (stable >= 5) return;
          } else if (i >= 0 && attempt % 5 === 4) current.current.navigation.reveal(i);
          await frame();
        }
        if (valid() && !stable) missed();
        return;
      }
    } catch {
      if (valid()) missed();
    } finally {
      if (valid()) {
        // Older saved positions predate the half-screen rule.
        if (goal.kind === "restore" && distanceFromBottom(el) <= el.clientHeight / 2) followLatest();
        navigating.current = false;
        el.dispatchEvent(new Event("scroll"));
      }
    }
  }

  useLayoutEffect(() => {
    const el = activeScrollRef.current;
    if (!identity || !el || !visible) return;
    const saved = readAnchor(identity);
    shouldStickToBottomRef.current = !saved;
    if (saved) void navigate({ kind: "restore", anchor: saved });
    let last: Anchor | undefined;
    let timer = 0;
    const remember = () => {
      if (navigating.current || !el.clientHeight) return;
      // Re-entry policy only. Keep the live scroll threshold at 2px so
      // even a small intentional scroll pauses following until the user returns.
      if (shouldStickToBottomRef.current || distanceFromBottom(el) <= el.clientHeight / 2) {
        last = undefined;
        saveAnchor(identity);
      } else {
        last = capture(el, current.current.timeline) || last;
        if (last) saveAnchor(identity, last);
      }
    };
    const schedule = () => {
      clearTimeout(timer);
      timer = window.setTimeout(remember, 180);
    };
    const events = ["wheel", "touchstart", "pointerdown", "keydown"];
    for (const event of events) el.addEventListener(event, cancelTargetSeqScroll, { passive: true });
    el.addEventListener("scroll", schedule);
    window.addEventListener("pagehide", remember);
    return () => {
      clearTimeout(timer);
      remember();
      cancelTargetSeqScroll();
      el.removeEventListener("scroll", schedule);
      window.removeEventListener("pagehide", remember);
      for (const event of events) el.removeEventListener(event, cancelTargetSeqScroll);
    };
  }, [identity, visible]);

  useLayoutEffect(() => {
    const { targetSeq, targetSeqRequestKey, sessionKey } = ctx;
    if (!targetSeq) { targetSeqScrollKeyRef.current = ""; return; }
    if (!visible || !sessionKey) return;
    targetSeqScrollKeyRef.current = `${sessionKey}:${targetSeq}:${targetSeqRequestKey}`;
    void navigate({ kind: "search", seq: targetSeq });
  }, [identity, ctx.targetSeq, ctx.targetSeqRequestKey, visible]);

  const jumpToCurrentTurn = () => {
    const el = activeScrollRef.current;
    if (!el) return;
    const anchor = capture(el, ctx.timeline);
    if (anchor) void navigate({ kind: "turn", anchor });
  };
  return { cancelTargetSeqScroll, jumpToCurrentTurn };
}
