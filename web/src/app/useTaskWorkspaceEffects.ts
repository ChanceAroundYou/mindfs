import { useEffect } from "react";

type TaskWorkspaceEffectsProps = {
  bootstrapPhase: string;
  currentRootId?: string | null;
  currentRootIdRef: { current: string | null };
  setAgentsVersion: (update: (value: number) => number) => void;
  loadTaskIndex: (rootId?: string | null) => Promise<void>;
};

// 跨项目列表由 useAppInit 等目录就绪后加载。
export function useTaskWorkspaceEffects({
  bootstrapPhase,
  currentRootIdRef,
  setAgentsVersion,
  loadTaskIndex,
}: TaskWorkspaceEffectsProps) {
  useEffect(() => {
    if (bootstrapPhase !== "ready") return;
    setAgentsVersion((value) => value + 1);
    void loadTaskIndex(currentRootIdRef.current);
  }, [
    bootstrapPhase,
    loadTaskIndex,
    setAgentsVersion,
  ]);
}
