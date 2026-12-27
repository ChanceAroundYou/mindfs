import { useCallback, useRef } from "react";
import { getRootNodeId } from "../services/net/rootNode";
import { protectedAPIReady } from "../services/net/api";
import { reportError } from "../services/net/error";
import { fetchTaskIndex, type TaskDetail } from "../services/tasks";
import { mergeTaskIndex } from "../services/task/indexProjection";
import { beginTaskIndex } from "../services/task/indexFlight";
import type { UseTaskBoardParams } from "./useTaskBoard";

type Params = Pick<UseTaskBoardParams, "mainView" | "currentRootIdRef" | "currentRootNodeIdRef" | "managedRootByIdRef" | "taskDetailsByIdRef" | "kanbanLoadSeqRef" | "kanbanAbortRef" | "setKanbanTasksLoading" | "t"> & {
  loadKanbanTasks: (rootId?: string | null, force?: boolean) => Promise<void>;
  applyTaskDetails: (rootId: string, details: TaskDetail[], persist?: boolean) => void;
  pruneTaskDetails: (rootId: string, ids: string[], nodeId?: string) => void;
};

export type TaskScope = { root: string | null | undefined; node: string | null | undefined; board: boolean };
export function taskScopeNeedsLoad(previous: TaskScope | null, next: TaskScope): boolean {
  return !previous || previous.root !== next.root || previous.node !== next.node || (!previous.board && next.board);
}

export function useTaskBoardIndex(params: Params) {
  const { mainView, currentRootIdRef, currentRootNodeIdRef, managedRootByIdRef, taskDetailsByIdRef,
    kanbanLoadSeqRef, kanbanAbortRef, setKanbanTasksLoading, t, loadKanbanTasks, applyTaskDetails, pruneTaskDetails } = params;
  const mainViewRef = useRef(mainView);
  mainViewRef.current = mainView;
  const loadTaskIndex = useCallback(async (rootId?: string | null) => {
    if (mainViewRef.current === "board") {
      await loadKanbanTasks(rootId, true);
      return;
    }
    if (!protectedAPIReady()) return;
    const targetRoot = rootId || currentRootIdRef.current;
    if (!targetRoot) {
      await loadKanbanTasks(rootId);
      return;
    }
    const resolveNode = () => String(
      (targetRoot === currentRootIdRef.current && currentRootNodeIdRef.current)
      || (managedRootByIdRef.current as Record<string, any>)[targetRoot]?._nodeId
      || getRootNodeId(targetRoot)
      || "",
    ).trim() || undefined;
    const snapNode = resolveNode();
    const seq = ++kanbanLoadSeqRef.current;
    kanbanAbortRef.current?.abort();
    const controller = new AbortController();
    kanbanAbortRef.current = controller;
    const valid = () => !controller.signal.aborted && seq === kanbanLoadSeqRef.current && resolveNode() === snapNode;
    const flight = beginTaskIndex(targetRoot, snapNode);
    try {
      const response = await fetchTaskIndex(targetRoot, snapNode);
      if (!valid()) return;
      const result = flight.reconcile(response);
      if (result.details) {
        for (const detail of result.details) detail.task._nodeId ||= snapNode;
        applyTaskDetails(targetRoot, result.details, false);
      } else {
        const details = result.tasks.map((task) => {
          task._nodeId ||= snapNode;
          const current = taskDetailsByIdRef.current[task.id];
          return mergeTaskIndex(task, current);
        });
        applyTaskDetails(targetRoot, details, false);
      }
      pruneTaskDetails(targetRoot, result.keepIds, snapNode);
    } catch (err) {
      if (!valid() || (err as any)?.name === "AbortError") return;
      reportError("file.write_failed", String((err as Error)?.message || t("task.loadFailed")));
    } finally {
      flight.close();
      if (valid()) setKanbanTasksLoading(false);
    }
  }, [applyTaskDetails, loadKanbanTasks, pruneTaskDetails, t]);

  return loadTaskIndex;
}
