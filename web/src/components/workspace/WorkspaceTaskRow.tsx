import React from "react";
import type { WorkspaceTaskItem } from "../../shared/workspaceBoardTypes";
import { TaskCardRows, type TaskCardRowsProps } from "../task/TaskCardRows";

export type WorkspaceCardBindings = Pick<TaskCardRowsProps, "sessionByKey" | "onMove"> & {
  onOpenSession: (key: string, rootId: string, taskId: string, nodeId: string) => void;
  onOpenTask: (item: WorkspaceTaskItem) => void;
};

// 工作台从聚合结果取归属，不能用当前看板的项目或按同名 root 反查节点。
export function WorkspaceTaskRow({ item, projectName, color, onOpenTask, sessionByKey, onMove, onOpenSession }: WorkspaceCardBindings & {
  item: WorkspaceTaskItem;
  projectName: string;
  color: string | null;
}) {
  const task = { ...item.task, root_id: item.root_id, _nodeId: item.nodeId };
  return (
    <TaskCardRows
      task={task}
      projectName={projectName}
      onOpen={() => onOpenTask(item)}
      sessionKeys={task.main_session_key ? [task.main_session_key] : []}
      sessionByKey={sessionByKey}
      getNodeColor={() => color}
      onOpenSession={(key) => onOpenSession(key, item.root_id, task.id, item.nodeId)}
      onMove={onMove}
      showStatus
      hideSessionError={task.status === "cancelled"}
    />
  );
}
