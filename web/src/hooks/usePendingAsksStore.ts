import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { getActiveNodeId, getNodes, isSelfNodeConnection } from "../services/net/nodeRegistry";
import { sessionService } from "../services/session";
import { answerGlobalPendingAsk, fetchPendingAsksByNode } from "../services/pendingAsks";
import type { PendingAskAnswerInput } from "../services/task/pendingAsk";
import {
  collectPendingAskTargets,
  flattenPendingAsks,
  hasNewLocalActionApproval,
  isPendingAskRefreshEvent,
  mergePendingAskBuckets,
  type PendingAskBuckets,
  type PendingAskNodeItem,
} from "../shared/pendingAskTypes";

// 全局待办（动作审批）的数据层：
// - 初始挂载拉一次；
// - `mindfs:nodes-changed` 后按新节点清单重拉；
// - WS `pending_asks.changed` 与 `ws.reconnected` 都触发重拉（断线重连不能只靠增量）；
// - 每节点独立成败，失败保留该节点上一轮快照（mergePendingAskBuckets）。

export type PendingAsksStoreState = {
  asks: PendingAskNodeItem[];
  buckets: PendingAskBuckets;
  answeringId: string | null;
  error: string | null;
  refresh: () => Promise<void>;
  answerAsk: (ask: PendingAskNodeItem, input: PendingAskAnswerInput) => Promise<void>;
};

export function usePendingAsksStore(notifyApproval?: () => void): PendingAsksStoreState {
  const [buckets, setBuckets] = useState<PendingAskBuckets>({});
  const [answeringId, setAnsweringId] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const seqRef = useRef(0);
  const bucketsRef = useRef<PendingAskBuckets>({});
  const notifyRef = useRef(notifyApproval);
  notifyRef.current = notifyApproval;

  const refresh = useCallback(async () => {
    const seq = ++seqRef.current;
    const nodes = getNodes();
    const targets = collectPendingAskTargets(nodes, getActiveNodeId() || "");
    const previous = bucketsRef.current;
    const results = await fetchPendingAsksByNode(targets, (result) => {
      if (seq !== seqRef.current) return;
      const next = mergePendingAskBuckets(bucketsRef.current, [result]);
      bucketsRef.current = next;
      setBuckets(next);
    });
    if (seq !== seqRef.current) return;
    const next = mergePendingAskBuckets(bucketsRef.current, results);
    // Only notify when the node table identifies a self connection. `local` is a
    // compatibility fallback id, not proof that a particular result belongs here.
    const self = nodes.find(isSelfNodeConnection)?.id;
    if (self && hasNewLocalActionApproval(previous, next, self)) notifyRef.current?.();
    bucketsRef.current = next;
    setBuckets(next);
    const failed = results.find((result) => !result.ok);
    setError(failed ? failed.error || "pending asks refresh failed" : null);
  }, []);

  useEffect(() => {
    void refresh();
    const onNodesChanged = () => {
      void refresh();
    };
    if (typeof window !== "undefined") {
      window.addEventListener("mindfs:nodes-changed", onNodesChanged);
    }
    let timer: ReturnType<typeof setTimeout> | undefined;
    const unsubscribe = sessionService.dispatcher.subscribeEvents((event) => {
      const eventType = String(event?.type || "");
      if (eventType === "pending_asks.changed" || eventType === "ws.reconnected" || isPendingAskRefreshEvent(eventType)) {
        timer ??= setTimeout(() => {
          timer = undefined;
          void refresh();
        }, 250);
      }
    });
    return () => {
      clearTimeout(timer);
      if (typeof window !== "undefined") {
        window.removeEventListener("mindfs:nodes-changed", onNodesChanged);
      }
      unsubscribe();
    };
  }, [refresh]);

  const answerAsk = useCallback(
    async (ask: PendingAskNodeItem, input: PendingAskAnswerInput) => {
      if (!ask?.id || answeringId) throw new Error("Ask unavailable");
      setAnsweringId(ask.id);
      setError(null);
      try {
        await answerGlobalPendingAsk(ask, input);
        await refresh();
      } catch (err) {
        const message = err instanceof Error ? err.message : String(err);
        setError(message);
        throw err;
      } finally {
        setAnsweringId(null);
      }
    },
    [answeringId, refresh],
  );

  const asks = useMemo(() => flattenPendingAsks(buckets), [buckets]);

  return { asks, buckets, answeringId, error, refresh, answerAsk };
}
