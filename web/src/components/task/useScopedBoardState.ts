import { useCallback, useReducer } from "react";

type BoardState = { inputs: Set<string>; groups: Set<string>; columns: Set<string> };
const boards = new Map<string, BoardState>();

/** Presentation state belongs to a node and project, not to the last opened board. */
export function useScopedBoardState(node: string, root: string) {
  const key = JSON.stringify([node, root]);
  const [, render] = useReducer((version: number) => version + 1, 0);
  let state = boards.get(key);
  if (!state) {
    state = { inputs: new Set(), groups: new Set(["archived"]), columns: new Set() };
    boards.set(key, state);
  }
  const update = useCallback((field: keyof BoardState, action: React.SetStateAction<Set<string>>) => {
    const current = boards.get(key);
    if (!current) return;
    const next = typeof action === "function" ? action(current[field]) : action;
    boards.set(key, { ...current, [field]: next });
    render();
  }, [key]);
  return {
    expandedTaskInputIds: state.inputs,
    collapsedTaskCompletionGroups: state.groups,
    collapsedKanbanColumns: state.columns,
    setExpandedTaskInputIds: (action: React.SetStateAction<Set<string>>) => update("inputs", action),
    setCollapsedTaskCompletionGroups: (action: React.SetStateAction<Set<string>>) => update("groups", action),
    setCollapsedKanbanColumns: (action: React.SetStateAction<Set<string>>) => update("columns", action),
  };
}
