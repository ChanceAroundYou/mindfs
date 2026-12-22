import { useI18n } from "../i18n";
import { isTaskStarted } from "./appTask";
import type { KanbanTask } from "../services/tasks";
import type { KanbanColumn } from "../components/task/taskBoardTypes";

/**
 * 看板四列（未开始/待处理/运行中/已结束 + 已结束里的完成/取消/归档分组）。
 */
export type UseAppKanbanColumnsParams = {
  kanbanTasks: KanbanTask[];
  t: ReturnType<typeof useI18n>["t"];
};

/**
 * 列 = 任务状态 + pending 的启动事实：pending 由 started_at 拆成
 * 未开始与待处理；「已结束」再按 success / cancelled / archived 分组。
 *
 * **别在这里滤掉空分组**：TaskBoardView 用「groups 非空」判断要不要画分组行；
 * 滤掉「已完成」后，只要「已取消」还有任务，列头就会显示两状态总和，
 * 于是出现「列头有数字、里面只有一个分组」的错位。
 */
export function useAppKanbanColumns(params: UseAppKanbanColumnsParams) {
  const { kanbanTasks, t } = params;

  const kanbanColumns: KanbanColumn[] = [
    {
      index: 0,
      name: t("task.column.pending"),
      tasks: kanbanTasks.filter((task) => task.status === "pending" && !isTaskStarted(task)),
    },
    {
      index: 1,
      // pending 且已经启动过：仍在等 Router/节点/用户处理，包括 Ask 与审批。
      name: t("task.column.waitingUser"),
      tasks: kanbanTasks.filter((task) => task.status === "pending" && isTaskStarted(task)),
    },
    {
      index: 2,
      name: t("task.column.running"),
      tasks: kanbanTasks.filter((task) => task.status === "running"),
    },
    {
      index: 3,
      // 已结束 = 完成 + 取消 + 归档（归档是终态上的独立 UI 分组，不是新的 Task 状态）。
      // 三组之和必须等于 tasks，否则列头数字会对不上。
      name: t("task.column.ended"),
      tasks: kanbanTasks.filter((task) => task.status === "success" || task.status === "cancelled"),
      groups: [{
        key: "success",
        name: t("task.group.completed"),
        tone: "success" as const,
        tasks: kanbanTasks.filter((task) => !task.archived_at && task.status === "success"),
      }, {
        key: "cancelled",
        name: t("task.group.cancelled"),
        tone: "muted" as const,
        tasks: kanbanTasks.filter((task) => !task.archived_at && task.status === "cancelled"),
      }, {
        key: "archived",
        name: t("task.group.archived"),
        tone: "muted" as const,
        tasks: kanbanTasks.filter((task) => !!task.archived_at),
      }],
      // 别在这里滤掉空分组：TaskBoardView 用「groups 非空」决定走不走分组渲染，
      // 空组由渲染层显示成 0。
    },
  ];

  return {
    kanbanColumns,
  };
}
