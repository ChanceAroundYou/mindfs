import { getRootNodeId } from "../../services/net/rootNode";
import { coveredTailReset } from "../../services/session/sessionWindowFetch";
import type { SessionWindow } from "../../services/session/sessionTypes";
import { useCallback, useEffect, useRef } from "react";
import type { Dispatch, MutableRefObject, SetStateAction } from "react";
import { sessionService } from "../../services/session";

export function matchesContinuation(
  payload: Record<string, unknown> | undefined, root: string, node: string | undefined, key: string,
) {
  return !!root && !!node && payload?.root_id === root && payload.session_key === key &&
    (payload._nodeId || payload.nodeId) === node && Number(payload.seq) > 0;
}

type TailRefreshOptions = {
  sessionKey: string | null;
  rootId: string;
  nodeId?: string;
  tail: MutableRefObject<SessionWindow | null>;
  reading: MutableRefObject<boolean>;
  shouldStickToBottomRef: MutableRefObject<boolean>;
  isPrependingRef: MutableRefObject<boolean>;
  setRefreshToken: Dispatch<SetStateAction<number>>;
};

/** 新回合落盘、重连或标签页重新可见后，重拉尾部窗口补齐已打开视图。 */
export function useSessionTailRefresh({
  sessionKey, rootId, nodeId, tail, reading,
  shouldStickToBottomRef,
  isPrependingRef,
  setRefreshToken,
}: TailRefreshOptions) {
  // CUSTOM(G-TK): 自动补尾部的去抖定时器，卸载时必须清掉。
  const tailRefreshTimerRef = useRef<number | null>(null);

  // CUSTOM(G-TK): 条件与手动同步共用 refreshToken 通道，但只在用户仍跟随底部、
  // 且没有前插回补在跑时触发，避免把正在看历史的人拽走。
  const scheduleTailRefresh = useCallback(() => {
    if (tailRefreshTimerRef.current !== null) window.clearTimeout(tailRefreshTimerRef.current);
    tailRefreshTimerRef.current = window.setTimeout(() => {
      tailRefreshTimerRef.current = null;
      if (!shouldStickToBottomRef.current || isPrependingRef.current) return;
      setRefreshToken((value) => value + 1);
    }, 250);
  }, [isPrependingRef, shouldStickToBottomRef, setRefreshToken]);

  useEffect(() => {
    if (!sessionKey) return;
    const onVisibility = () => {
      if (document.visibilityState === "visible") scheduleTailRefresh();
    };
    // Slow windows can outlast a writer flush interval. Wait for the current
    // read to finish and combine further commits into one trailing read.
    let deferred: number | undefined;
    const reconcile = () => {
      if (deferred !== undefined) return;
      if (reading.current || !shouldStickToBottomRef.current || isPrependingRef.current) {
        deferred = window.setTimeout(() => {
          deferred = undefined;
          reconcile();
        }, 750);
        return;
      }
      scheduleTailRefresh();
    };
    const unsubscribe = sessionService.dispatcher.subscribeEvents((event) => {
      // 全局事件（ws.reconnected）没有 sessionKey；会话事件必须精确匹配。
      if (event.sessionKey && event.sessionKey !== sessionKey) return;
      if (event.type === "session.tail.updated" && matchesContinuation(event.payload, rootId, nodeId || getRootNodeId(rootId), sessionKey)) {
        reconcile();
        return;
      }
      if (event.type === "session.stream.reset" && coveredTailReset(event.payload, rootId, nodeId, tail.current)) return;
      if (
        event.type === "session.done" ||
        event.type === "session.stream.reset" ||
        event.type === "ws.reconnected"
      ) {
        scheduleTailRefresh();
      }
    });
    window.addEventListener("focus", scheduleTailRefresh);
    document.addEventListener("visibilitychange", onVisibility);
    return () => {
      unsubscribe();
      window.clearTimeout(deferred);
      window.removeEventListener("focus", scheduleTailRefresh);
      document.removeEventListener("visibilitychange", onVisibility);
      if (tailRefreshTimerRef.current !== null) {
        window.clearTimeout(tailRefreshTimerRef.current);
        tailRefreshTimerRef.current = null;
      }
    };
  }, [sessionKey, rootId, nodeId, tail, reading, shouldStickToBottomRef, isPrependingRef, scheduleTailRefresh]);
}
