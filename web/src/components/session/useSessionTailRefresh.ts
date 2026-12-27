import { coveredTailReset } from "../../services/session/sessionWindowFetch";
import type { SessionWindow } from "../../services/session/sessionTypes";
import { useCallback, useEffect, useRef } from "react";
import type { Dispatch, MutableRefObject, SetStateAction } from "react";
import { sessionService } from "../../services/session";

type TailRefreshOptions = {
  sessionKey: string | null;
  rootId: string;
  nodeId?: string;
  tail: MutableRefObject<SessionWindow | null>;
  shouldStickToBottomRef: MutableRefObject<boolean>;
  isPrependingRef: MutableRefObject<boolean>;
  setRefreshToken: Dispatch<SetStateAction<number>>;
};

/** 新回合落盘、重连或标签页重新可见后，重拉尾部窗口补齐已打开视图。 */
export function useSessionTailRefresh({
  sessionKey, rootId, nodeId, tail,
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
    const unsubscribe = sessionService.dispatcher.subscribeEvents((event) => {
      // 全局事件（ws.reconnected）没有 sessionKey；会话事件必须精确匹配。
      if (event.sessionKey && event.sessionKey !== sessionKey) return;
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
      window.removeEventListener("focus", scheduleTailRefresh);
      document.removeEventListener("visibilitychange", onVisibility);
      if (tailRefreshTimerRef.current !== null) {
        window.clearTimeout(tailRefreshTimerRef.current);
        tailRefreshTimerRef.current = null;
      }
    };
  }, [sessionKey, rootId, nodeId, tail, scheduleTailRefresh]);
}
