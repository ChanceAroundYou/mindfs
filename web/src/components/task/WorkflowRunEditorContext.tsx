// run 模式编辑器的启动通道：看板深处的 RunViewEntry 不层层上抛 props，
// 而是经 context 把 {rootId, taskId, nodeId} 交给看板面板，由面板打开编辑器。
// 不在 provider 内（看板外）时 launcher 为 null，调用方按「不渲染入口」处理。
import React, { createContext, useContext } from "react";

/** 打开 run 模式编辑器所需的坐标。 */
export type WorkflowRunEditorLaunchTarget = {
  rootId: string;
  taskId: string;
  nodeId?: string;
};

type WorkflowRunEditorLauncher = (target: WorkflowRunEditorLaunchTarget) => void;

const WorkflowRunEditorLauncherContext = createContext<WorkflowRunEditorLauncher | null>(null);

/** 看板内的消费方用这个发起 run 编辑；看板外返回 null。 */
export function useWorkflowRunEditorLauncher(): WorkflowRunEditorLauncher | null {
  return useContext(WorkflowRunEditorLauncherContext);
}

export function WorkflowRunEditorProvider({
  onLaunch,
  children,
}: {
  onLaunch: WorkflowRunEditorLauncher;
  children: React.ReactNode;
}) {
  return (
    <WorkflowRunEditorLauncherContext.Provider value={onLaunch}>
      {children}
    </WorkflowRunEditorLauncherContext.Provider>
  );
}