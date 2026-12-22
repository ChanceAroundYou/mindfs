import React, { createContext, useContext } from "react";
import { usePendingAsksStore, type PendingAsksStoreState } from "../hooks/usePendingAsksStore";
import type { PendingAskAnswerInput } from "../services/task/pendingAsk";
import type { PendingAskBuckets, PendingAskNodeItem } from "../shared/pendingAskTypes";

// 全局待办上下文：根组件挂一次取数，全局面板与会话页共用同一份数据，
// 避免每个会话/面板各拉一遍、答完后各自状态不同步。

export type PendingAsksContextValue = PendingAsksStoreState;

const EMPTY_STATE: PendingAsksContextValue = {
  asks: [],
  buckets: {} as PendingAskBuckets,
  answeringId: null,
  error: null,
  refresh: async () => {},
  answerAsk: async (_ask: PendingAskNodeItem, _input: PendingAskAnswerInput) => {},
};

const PendingAsksContext = createContext<PendingAsksContextValue>(EMPTY_STATE);

export function PendingAsksProvider({ children }: { children: React.ReactNode }) {
  const store = usePendingAsksStore();
  return <PendingAsksContext.Provider value={store}>{children}</PendingAsksContext.Provider>;
}

export function usePendingAsks(): PendingAsksContextValue {
  return useContext(PendingAsksContext);
}
