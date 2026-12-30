import { useEffect, useMemo, useRef } from "react";
import { parseTaskProjectScopeKey } from "./appTask";
import { takePendingReplySession } from "../services/net/replyPoller";
import { notificationTaskId, readURLState, type URLState } from "../shared/navigationURL";
import { sessionService } from "../services/session";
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
  const openSession = domain.handleSessionChipClick;
  const latest = useRef({ taskDetailsById, applyTaskDetails, openSession });
  latest.current = { taskDetailsById, applyTaskDetails, openSession };
  const ready = state.bootstrapState.phase === "ready";
  useEffect(() => {
    if (!ready) return;
    let request = 0;
    const openTask = async (target: URLState, notification = false) => {
      const token = ++request;
      const { task, taskRoot, taskNode } = target;
      if (!task) { setSelectedKanbanTaskId(""); return; }
      const root = taskRoot || target.root;
      const node = notification ? taskNode : taskNode || target.node;
      if (!root) return;
      const known = latest.current.taskDetailsById[task]?.task;
      if (!notification && known?.root_id === root && (!node || known._nodeId === node)) {
        setSelectedKanbanTaskId(task);
        return;
      }
      const before = window.location.search;
      const rows = await fetchTaskDetails(root, { taskId: task }, node).catch(() => []);
      const detail = rows.find(row => row.task?.id === task && row.task.root_id === root);
      if (!detail || token !== request || window.location.search !== before) return;
      latest.current.applyTaskDetails(root, [{ ...detail, task: { ...detail.task, _nodeId: node } }], false);
      if (notification) {
        recordTask(task, root, node || "");
        void sessionService.markCompletionRead(root, "task:" + task, node);
      }
      setSelectedKanbanTaskId(task);
    };
    const onRestore = (e: Event) => void openTask((e as CustomEvent<URLState>).detail);
    const openReply = (detail: unknown) => {
      if (!detail || typeof detail !== "object") return;
      const { sessionKey, rootId, nodeId } = detail as Record<string, unknown>;
      const key = typeof sessionKey === "string" ? sessionKey.trim() : "";
      const root = typeof rootId === "string" ? rootId.trim() : "";
      const node = typeof nodeId === "string" ? nodeId.trim() : "";
      if (!root || !key) return;
      const task = notificationTaskId(key);
      if (task === undefined) {
        request++;
        latest.current.openSession(key, root, node);
      } else if (task) {
        void openTask({ ...readURLState(), task, taskRoot: root, taskNode: node }, true);
      }
    };

    // MainActivity stores the tap for cold start and also dispatches it 250 ms
    // later. Drain the bridge on warm taps too, so a rerender cannot replay one.
    let cold = takePendingReplySession();
    const onReply = (e: Event) => {
      const detail = (e as CustomEvent).detail;
      const pending = takePendingReplySession();
      if (!pending && cold && detail?.sessionKey === cold.sessionKey &&
          detail.rootId === cold.rootId && (detail.nodeId || "") === (cold.nodeId || "")) {
        cold = null;
        return;
      }
      cold = null;
      openReply(detail);
    };
    window.addEventListener("mindfs:navigation-restore", onRestore);
    window.addEventListener("mindfs:open-reply-session", onReply);
    const initial = readURLState();
    if (cold) openReply(cold);
    else if (initial.task) void openTask(initial);
    return () => {
      request++;
      window.removeEventListener("mindfs:navigation-restore", onRestore);
      window.removeEventListener("mindfs:open-reply-session", onReply);
    };
  }, [ready, setSelectedKanbanTaskId]);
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
