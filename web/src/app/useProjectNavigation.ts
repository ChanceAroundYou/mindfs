import { useEffect, useMemo, useRef } from "react";
import { parseTaskProjectScopeKey } from "./appTask";
import { readURLState, type URLState } from "../shared/navigationURL";
import { fetchTaskDetails } from "../services/tasks";
import type { AppRootViewProps } from "./AppRootView";
import type { ProjectOption } from "../layout/ProjectNavigation";
import { navigateBack, navigateURLState, replaceNavigationTarget } from "../services/platform/backNavigation";

export function recordTask(task: string, taskRoot: string, taskNode: string) {
  navigateURLState({ ...readURLState(), task, taskRoot, taskNode });
}

export function closeTask() {
  const state = readURLState();
  if (!state.task) return;
  if (!navigateBack()) replaceNavigationTarget({ ...state, task: "", taskRoot: "", taskNode: "" });
}

export function useProjectNavigation({ state, view, domain }: AppRootViewProps) {
  const { currentRootNodeId, taskCreateProjectOptions, setSelectedKanbanTaskId, taskDetailsById, applyTaskDetails, rootEntries } = state;
  const { openWorkspaceProject } = view;
  const { actionHandlers } = domain;
  const latest = useRef({ taskDetailsById, applyTaskDetails });
  latest.current = { taskDetailsById, applyTaskDetails };
  useEffect(() => {
    let request = 0;
    const restore = async (target: URLState) => {
      const token = ++request;
      const { task, taskRoot, taskNode } = target;
      if (!task) { setSelectedKanbanTaskId(""); return; }
      const known = latest.current.taskDetailsById[task]?.task;
      if (known && (!taskRoot || known.root_id === taskRoot) && (!taskNode || !known._nodeId || known._nodeId === taskNode)) {
        setSelectedKanbanTaskId(task);
        return;
      }
      const root = taskRoot || target.root;
      const node = taskNode || target.node;
      if (!root) return;
      const rows = await fetchTaskDetails(root, {}, node).catch(() => []);
      const detail = rows.find(row => row.task.id === task && row.task.root_id === root);
      if (!detail || token !== request || readURLState().task !== task) return;
      latest.current.applyTaskDetails(root, [{ ...detail, task: { ...detail.task, _nodeId: node } }], false);
      setSelectedKanbanTaskId(task);
    };
    const onRestore = (e: Event) => void restore((e as CustomEvent<URLState>).detail);
    window.addEventListener("mindfs:navigation-restore", onRestore);
    if (readURLState().task) void restore(readURLState());
    return () => { request++; window.removeEventListener("mindfs:navigation-restore", onRestore); };
  }, [setSelectedKanbanTaskId]);
  return useMemo(() => {
    const nodeNames = new Map(rootEntries.map(entry => {
      const r = entry as typeof entry & { _nodeId?: string; _nodeName?: string };
      return [r._nodeId, r._nodeName] as const;
    }));
    const projects = taskCreateProjectOptions.map(({ value, label, color }) => {
      const { rootId: root, nodeId: node } = parseTaskProjectScopeKey(value);
      const nodeName = nodeNames.get(node) || node;
      return { root, node, nodeName, color, name: label.endsWith(" · " + nodeName) ? label.slice(0, -nodeName.length - 3) : label };
    });
    return {
      projects, node: currentRootNodeId || "",
      chat: (root: string, node: string) => { void openWorkspaceProject(root, node, "chat"); },
      choose: ({ root, node }: ProjectOption) => {
        if (state.mainView === "files") {
          void actionHandlers.open_dir({ root, nodeId: node, path: root, isRoot: true, forceDirectory: true, switchToFiles: true });
        } else if (state.currentRootId !== root || currentRootNodeId !== node) {
          void openWorkspaceProject(root, node, readURLState().router);
        }
      },
    };
  }, [taskCreateProjectOptions, currentRootNodeId, rootEntries, state.currentRootId, state.mainView, actionHandlers, openWorkspaceProject]);
}
