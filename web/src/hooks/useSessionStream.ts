import { useEffect, useMemo, useRef, useState } from "react";
import { sessionService, isPersistedSeq } from "../services/session";
import type { SessionBlockMapLike } from "./sessionBlocks";
import { translateNow } from "../i18n";
import { createTimelineChunkCache, buildTimelineIncremental } from "./sessionTimelineCache";
import {
  dropDuplicatedTransientThoughts,
  dropPersistedTurnTails,
  finishSessionTimeline,
  type ExchangeAuxMapLike,
  type ExchangeLike,
  type UseSessionStreamResult,
} from "./sessionTimeline";

export { groupConsecutiveToolCalls } from "./sessionTimeline";
export type { TimelineItem } from "./sessionTimeline";

function splitExchanges(exchanges: ExchangeLike[]) {
  const persisted: ExchangeLike[] = [];
  const transient: ExchangeLike[] = [];
  for (const exchange of exchanges) {
    if (isPersistedSeq(exchange.seq)) persisted.push(exchange);
    else transient.push(exchange);
  }
  return { persisted, transient };
}

export function useSessionStream(
  sessionKey: string | null,
  exchanges: ExchangeLike[] = [],
  exchangeAux: ExchangeAuxMapLike = {},
  sessionPending = false,
  blocks: SessionBlockMapLike = {},
  orderedHistory = false,
): UseSessionStreamResult {
  const streamScope = sessionService.dispatcher.streamScope;
  const [isStreaming, setIsStreaming] = useState(false);
  const [streamVersion, setStreamVersion] = useState(0);
  const [streamStatusText, setStreamStatusText] = useState("");
  const chunkVersionTimerRef = useRef<number | null>(null);
  const bumpStreamVersion = () => {
    if (chunkVersionTimerRef.current !== null) return;
    chunkVersionTimerRef.current = window.setTimeout(() => {
      chunkVersionTimerRef.current = null;
      setStreamVersion((value) => value + 1);
    }, 30);
  };

  // Project history is already ordered. Tool entries have no exchange seq,
  // but belong before their answer, not after the latest message.
  const split = orderedHistory ? { persisted: exchanges, transient: [] } : splitExchanges(exchanges);
  const persistedRef = useRef<ExchangeLike[]>([]);
  const persistedExchanges =
    persistedRef.current.length === split.persisted.length &&
    persistedRef.current.every((item, i) => item === split.persisted[i])
      ? persistedRef.current
      : (persistedRef.current = split.persisted);
  // 瞬时行做同样的身份稳定，避免无关重渲染让 timeline 换引用（R1）。
  const transientRef = useRef<ExchangeLike[]>([]);
  const transientExchanges =
    transientRef.current.length === split.transient.length &&
    transientRef.current.every((item, i) => item === split.transient[i])
      ? transientRef.current
      : (transientRef.current = split.transient);
  // 持久部分缓存：仅当持久 exchanges / aux / blocks 变化时重建。
  const timelineCacheRef = useRef(createTimelineChunkCache());
  const persistedCacheRef = useRef<{ key: unknown[]; value: any } | null>(null);
  const persistedKey = [persistedExchanges, exchangeAux, blocks];
  const persistedChanged =
    !persistedCacheRef.current ||
    persistedCacheRef.current.key.length !== persistedKey.length ||
    !persistedCacheRef.current.key.every((v, i) => v === persistedKey[i]);
  if (persistedChanged) {
    persistedCacheRef.current = {
      key: persistedKey,
      value: buildTimelineIncremental(
        persistedExchanges,
        exchangeAux,
        blocks,
        timelineCacheRef.current,
      ),
    };
  }
  const persistedBaseTimeline = persistedCacheRef.current!.value;

  const transientTimeline = useMemo(
    () =>
      buildTimelineIncremental(
        dropPersistedTurnTails(transientExchanges, persistedExchanges, blocks),
        {},
        {},
        timelineCacheRef.current,
      ),
    [transientExchanges, persistedExchanges, blocks],
  );
  const baseTimeline = useMemo(
    () => dropDuplicatedTransientThoughts([...persistedBaseTimeline, ...transientTimeline]),
    [persistedBaseTimeline, transientTimeline],
  );

  useEffect(() => {
    setStreamVersion(0);
    setStreamStatusText("");
    if (!sessionKey) {
      setIsStreaming(false);
      return;
    }
    setStreamStatusText("");
    setIsStreaming(
      sessionPending && sessionService.dispatcher.isSessionStreaming(sessionKey),
    );

    const unsubscribe = sessionService.dispatcher.subscribe(sessionKey, {
      onStream: (event) => {
        if (event.type === "message_chunk" || event.type === "thought_chunk") {
          bumpStreamVersion();
        } else {
          setStreamVersion((value) => value + 1);
        }
        if (!sessionPending) return;
        if (event.type === "recovery") {
          setStreamStatusText(event.data?.message || translateNow("session.recovering"));
          setIsStreaming(true);
          return;
        }
        if (event.type === "message_chunk") {
          setStreamStatusText("");
        }
        if (event.type === "message_done") {
          // 只完成一条 agent 消息；回合仍由带 turn identity 的 session.done 终止。
          setStreamStatusText("");
          return;
        }
        if (event.type === "error") {
          setStreamStatusText("");
          setIsStreaming(false);
        } else {
          setIsStreaming(!!sessionPending);
        }
      },
      onDone: () => {
        setStreamStatusText("");
        setIsStreaming(false);
      },
      onError: () => {
        setStreamStatusText("");
        setIsStreaming(false);
      },
    });

    return () => {
      unsubscribe();
      if (chunkVersionTimerRef.current !== null) {
        window.clearTimeout(chunkVersionTimerRef.current);
        chunkVersionTimerRef.current = null;
      }
    };
  }, [sessionKey, sessionPending, streamScope]);

  const settledTimeline = useMemo(
    () => finishSessionTimeline(baseTimeline, exchanges, blocks),
    [baseTimeline, exchanges, blocks],
  );

  return {
    timeline: settledTimeline,
    isStreaming: isStreaming && !!sessionPending,
    streamVersion,
    streamStatusText: sessionPending ? streamStatusText : "",
  };
}
