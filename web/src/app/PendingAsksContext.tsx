import React, { createContext, useContext } from "react";
import { usePendingAsksStore, type PendingAsksStoreState } from "../hooks/usePendingAsksStore";
import type { PendingAskAnswerInput } from "../services/task/pendingAsk";
import type { PendingAskBuckets, PendingAskNodeItem } from "../shared/pendingAskTypes";
import { useNotificationSound } from "./useNotificationSound";

// 全局待办上下文：根组件挂一次取数，全局面板与会话页共用同一份数据，
// 避免每个会话/面板各拉一遍、答完后各自状态不同步。

type Navigation = {
  projectName: (rootId: string, nodeId?: string) => string;
  openTask: (ask: PendingAskNodeItem) => Promise<boolean>;
};
export type PendingAsksContextValue = PendingAsksStoreState & Navigation;

const EMPTY_STATE: PendingAsksContextValue = {
  projectName: root => root,
  openTask: async () => false,
  asks: [],
  buckets: {} as PendingAskBuckets,
  answeringId: null,
  error: null,
  refresh: async () => {},
  answerAsk: async (_ask: PendingAskNodeItem, _input: PendingAskAnswerInput) => {},
};

const PendingAsksContext = createContext<PendingAsksContextValue>(EMPTY_STATE);

export function PendingAsksProvider({ children, projectName, openTask }: Navigation & { children: React.ReactNode }) {
  const { play } = useNotificationSound();
  const store = usePendingAsksStore(() => play("intervene"));
  return <PendingAsksContext.Provider value={{ ...store, projectName, openTask }}>{children}</PendingAsksContext.Provider>;
}

export function usePendingAsks(): PendingAsksContextValue {
  return useContext(PendingAsksContext);
}
