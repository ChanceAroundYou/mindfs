import { useCallback } from "react";
import { sessionService } from "../services/session";
import type { ActionHandlers } from "./useActionHandlers";
import { readURLState, type MainViewMode, type URLState } from "./appPath";
import { beginNavigationRestore, endNavigationRestore, navigateURLState } from "../services/platform/backNavigation";

/**
 * 工作台里的两个动作：回答 agent 的提问、从工作台打开某个项目。
 */
export type UseAppWorkspaceActionsParams = {
  actionHandlersRef: React.RefObject<ActionHandlers>;
  getNodeIdForRoot: (rootId: string) => string | undefined;
  switchMainView: (mode: MainViewMode) => void;
};

/**
 * handleAskUserAnswer 是看板/工作台面板上「等待你」那类提问的回传口，
 * 只做转发不做状态更新 —— 会话状态由 WS 回包驱动。
 *
 * openWorkspaceProject 里点项目 = 切到该项目并落到「项目看板」：先走
 * open_dir 把项目树/文件视图切过去（preservePluginQuery 保住插件查询），
 * 再把主视图切到 board。
 */
export function useAppWorkspaceActions(params: UseAppWorkspaceActionsParams) {
  const { actionHandlersRef, getNodeIdForRoot, switchMainView } = params;

  const handleAskUserAnswer = useCallback(
    async (input: {
      rootId: string;
      sessionKey: string;
      agent?: string;
      toolUseId: string;
      answers: Record<string, string>;
    }) => {
      await sessionService.answerQuestion(
        input.rootId,
        input.sessionKey,
        input.agent,
        input.toolUseId,
        input.answers,
      );
    },
    [],
  );

  const openWorkspaceProject = useCallback(async (rootId: string, nodeId?: string, router?: URLState["router"]) => {
    if (!rootId) return;
    // nodeId 由调用方从分组上带来：同名项目会在多台机器上各有一份（fn 与 pc 都有
    // `docs`），getNodeIdForRoot 只留得下第一个，按它兜底会把人送进另一台机器的空看板。
    const targetNodeId = String(nodeId || "").trim() || getNodeIdForRoot(rootId) || undefined;
    // R6：工作台里点项目 = 切到该项目并落到「项目看板」，而不是回到文件列表
    navigateURLState({ ...readURLState(), root: rootId, node: targetNodeId, file: "", session: "", cursor: 0, view: "board", task: "", taskRoot: "", taskNode: "", router });
    beginNavigationRestore();
    let opening: Promise<void>;
    try {
      opening = actionHandlersRef.current.open_dir({
        path: rootId,
        root: rootId,
        isRoot: true,
        forceDirectory: true,
        nodeId: targetNodeId,
        preservePluginQuery: true,
      });
      switchMainView("board");
    } finally { endNavigationRestore(); }
    await opening;
  }, [switchMainView, getNodeIdForRoot]);

  return {
    handleAskUserAnswer,
    openWorkspaceProject,
  };
}
