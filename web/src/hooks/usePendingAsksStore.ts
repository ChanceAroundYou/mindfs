import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { getActiveNodeId, getNodes, isSelfNodeConnection } from "../services/net/nodeRegistry";
import { currentUser } from "../services/net/authGate";
import { appURL } from "../services/net/base";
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
  type PendingAskNodeTarget,
} from "../shared/pendingAskTypes";

function accountKey() {
  const user = currentUser();
  return JSON.stringify([user?.id, user?.username]);
}

type NodeRead = {
  route: string;
  promise?: Promise<void>;
  invalidated: boolean;
  error?: string;
};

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
  const account = accountKey();
  const bucketsRef = useRef<PendingAskBuckets>({});
  const bucketAccount = useRef(account);
  const reads = useRef(new Map<string, NodeRead>());
  const notifyRef = useRef(notifyApproval);
  notifyRef.current = notifyApproval;

  const refresh = useCallback(async (dirty?: ReadonlySet<string>) => {
    if (account !== accountKey()) return;
    const nodes = getNodes();
    const targets = collectPendingAskTargets(nodes, getActiveNodeId() || "");
    const self = nodes.find(isSelfNodeConnection)?.id;
    const active = new Set(targets.map(target => target.id));
    const currentReads = reads.current;
    let nextBuckets = bucketsRef.current;
    for (const [id, read] of currentReads) {
      if (active.has(id) && read.route === appURL("/api/pending-asks", undefined, id || undefined)) continue;
      currentReads.delete(id);
      nextBuckets = { ...nextBuckets };
      delete nextBuckets[id];
    }
    if (nextBuckets !== bucketsRef.current) {
      bucketsRef.current = nextBuckets;
      setBuckets(nextBuckets);
      setError([...currentReads.values()].find(read => read.error)?.error ?? null);
    }
    const alive = (id: string, read: NodeRead) =>
      reads.current === currentReads && currentReads.get(id) === read && accountKey() === account;
    const readTarget = async (target: PendingAskNodeTarget) => {
      const id = target.id;
      const route = appURL("/api/pending-asks", undefined, id || undefined);
      const existing = currentReads.get(id);
      const invalidated = dirty?.has(id) || dirty?.has("");
      if (existing?.promise) {
        if (invalidated) existing.invalidated = true;
        return existing.promise;
      }
      if (existing && !invalidated && !existing.error) return;
      const read = existing ?? { route, invalidated: false };
      currentReads.set(id, read);
      read.promise = (async () => {
        do {
          read.invalidated = false;
          const [result] = await fetchPendingAsksByNode([target]);
          if (!alive(id, read)) return;
          read.error = result.ok ? undefined : result.error || "pending asks refresh failed";
          if (result.ok) {
            const prev = bucketsRef.current;
            const next = { ...prev, ...mergePendingAskBuckets(prev, [result]) };
            if (self === id && hasNewLocalActionApproval(prev, next, id)) notifyRef.current?.();
            bucketsRef.current = next;
            setBuckets(next);
          }
          setError([...currentReads.values()].find(item => item.error)?.error ?? null);
        } while (read.invalidated);
      })().finally(() => { read.promise = undefined; });
      return read.promise;
    };
    await Promise.all(targets.map(readTarget));
  }, [account]);

  useEffect(() => {
    bucketAccount.current = account;
    bucketsRef.current = {};
    setBuckets({});
    setError(null);
    setAnsweringId(null);
    void refresh();
    const onNodesChanged = () => { void refresh(); };
    window.addEventListener("mindfs:nodes-changed", onNodesChanged);
    let timer: ReturnType<typeof setTimeout> | undefined;
    let dirty = new Set<string>();
    const unsubscribe = sessionService.dispatcher.subscribeEvents((event) => {
      const eventType = String(event?.type || "");
      if (!isPendingAskRefreshEvent(eventType)) return;
      const payload = event.payload;
      const node = String(payload?._nodeId || payload?.nodeId || payload?.switchedNode || "").trim();
      dirty.add(node);
      timer ??= setTimeout(() => {
        timer = undefined;
        const targets = dirty;
        dirty = new Set();
        void refresh(targets);
      }, 250);
    });
    return () => {
      reads.current = new Map();
      clearTimeout(timer);
      window.removeEventListener("mindfs:nodes-changed", onNodesChanged);
      unsubscribe();
    };
  }, [account, refresh]);

  const answerAsk = useCallback(
    async (ask: PendingAskNodeItem, input: PendingAskAnswerInput) => {
      if (bucketAccount.current !== account || accountKey() !== account || !ask?.id || answeringId) throw new Error("Ask unavailable");
      setAnsweringId(ask.id);
      setError(null);
      try {
        await answerGlobalPendingAsk(ask, input);
        await refresh(new Set([ask._nodeId || ""]));
      } catch (err) {
        const message = err instanceof Error ? err.message : String(err);
        if (accountKey() === account) setError(message);
        throw err;
      } finally {
        if (accountKey() === account) setAnsweringId(null);
      }
    },
    [account, answeringId, refresh],
  );

  const refreshAll = useCallback(() => refresh(new Set([""])), [refresh]);
  const asks = useMemo(() => flattenPendingAsks(buckets), [buckets]);

  return bucketAccount.current === account
    ? { asks, buckets, answeringId, error, refresh: refreshAll, answerAsk }
    : { asks: [], buckets: {}, answeringId: null, error: null, refresh: refreshAll, answerAsk };
}
