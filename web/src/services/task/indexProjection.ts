import type { KanbanTask, TaskDetail } from "./types";
import { shouldApplyTaskDetail } from "../taskDetailOrder";

export type IndexedTaskDetail = TaskDetail & { _indexOnly?: boolean; _liveTask?: boolean };

export function workspaceLiveTask(detail?: IndexedTaskDetail): KanbanTask | undefined {
  if (detail?._indexOnly && !detail._liveTask) return undefined;
  return detail?.task;
}

/** An index supplies the task row, but never replaces an existing event history. */
export function mergeTaskIndex(task: KanbanTask, current?: TaskDetail): IndexedTaskDetail {
  const indexed = current as IndexedTaskDetail | undefined;
  if (indexed?._indexOnly && indexed._liveTask && String(indexed.task.updated_at || "") >= String(task.updated_at || "")) {
    return indexed;
  }
  if (current && !(current as IndexedTaskDetail)._indexOnly) {
    return { ...current, task };
  }
  return { task, events: [], _indexOnly: true };
}

/** Enrich a newer index row with a slower complete response without rolling back its task state. */
export function mergeCompleteTaskDetail(incoming: TaskDetail, current?: TaskDetail): TaskDetail {
  if ((current as IndexedTaskDetail | undefined)?._indexOnly && !(incoming as IndexedTaskDetail)._indexOnly && !shouldApplyTaskDetail(current, incoming)) {
    return { ...incoming, task: current!.task };
  }
  return incoming;
}
