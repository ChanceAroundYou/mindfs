import React, { useEffect, useState } from "react";
import { taskStatusColor, taskStatusFillColor, taskStatusLabel } from "../../app/appTask";
import { useI18n } from "../../i18n/index";
import { SessionTypeIcon } from "../common/SessionTypeIcon";
import { RunGroupView } from "./RunGroupView";
import { RunTimeline } from "./RunTimeline";
import { ProjectExecutionStatus } from "./ProjectExecutionStatus";
import { isRunGroupExpanded, runHistoryGroups } from "./runTimelineModel";
import { NodeSettingsContext } from "./NodeSettings";
import { fetchSessionTail, fetchRunPreviews, updateNodeSettings, applyRunViewNodeSessionOperation, useRunViewEntry } from "./useRunViewEntry";
import { useWorkflowRunEditorLauncher } from "./WorkflowRunEditorContext";
import { currentTaskExecutors, type TaskExecutor } from "./taskExecutors";
import type { KanbanTask } from "../../shared/taskTypes";
import type { WorkflowNodeSessionOperation } from "../../shared/taskComments";

// 执行详情面板：由 TaskInspectEntries 的胶囊按钮展开，本身不再画按钮。
//
// 展开后直接是简化的节点结果，不再提供「返回留言板」——再点一次胶囊即可收起。
//
// 一个任务可能跑过很多轮（每条留言在 Router 决定走 workflow 后都可能新建一条
// WorkflowRun），而引擎只绑定最新一条。所以这里按轮次逐块展示，旧的在前；
// 轮次不再编号——每块靠工作流名与状态识别，重复的「第 N 轮」只是噪音。
//
// 直连对话任务没有 WorkflowRun，但直连本身就是一种节点：这里按同样的节点行
// 展示「直连对话」及其任务状态，会话入口跳任务主会话，不额外写提示文案。

export type RunViewEntryProps = {
  rootId: string;
  taskId: string;
  nodeId?: string;
  /** 任务头每次更新递增（父层传 task.updated_at）：引擎绑定可能在对话回合里变。 */
  refreshKey?: string;
  /** 由同一行的胶囊组控制；false 时面板不渲染内容（hook 仍挂载以保留状态）。 */
  open: boolean;
  onOpenSession: (sessionKey: string) => void;
  onExecutorsChange?: (executors: TaskExecutor[]) => void;
  /** 直连对话任务（`engine=conversation`）的执行会话就是任务主会话。 */
  fallbackSessionKey?: string;
  /** 任务状态：直连节点行沿用任务级状态，与详情面板标题同源。 */
  agents?: import("../../shared/agentTypes").AgentStatus[];
  taskStatus?: string;
  task?: KanbanTask;
  projectManaged?: boolean;
};

export function RunViewEntry({
  rootId,
  taskId,
  nodeId,
  refreshKey,
  open,
  onOpenSession,
  onExecutorsChange,
  fallbackSessionKey,
  agents,
  taskStatus,
  task,
  projectManaged,
}: RunViewEntryProps) {
  const { t } = useI18n();
  const [nodeOpsNonce, setNodeOpsNonce] = useState(0);
  const entryRefreshKey = `${refreshKey ?? ""}|${nodeOpsNonce}`;
  const { runId, engineReady, engine, runs, runsKey, loading, error } = useRunViewEntry(rootId, taskId, nodeId, entryRefreshKey, open);
  const readTail = React.useCallback((key: string) => fetchSessionTail(rootId, key, nodeId), [rootId, nodeId]);
  const previews = React.useCallback(() => fetchRunPreviews(rootId, taskId, runId, nodeId),
    [rootId, taskId, runId, nodeId]);
  const handleNodeSessionOperation = async (
    nodeID: string,
    operation: WorkflowNodeSessionOperation,
    sessionKey?: string,
    reason?: string,
  ) => {
    await applyRunViewNodeSessionOperation(rootId, taskId, nodeId, nodeID, operation, sessionKey, reason, runId);
    setNodeOpsNonce((n) => n + 1);
  };
  // 看板内才有 launcher；看板外（理论到不了）不渲染 run 编辑入口。
  const launchRunEditor = useWorkflowRunEditorLauncher();
  // 工作流级展开覆盖表：用户点过的那一条按手动值，其余按「只展开最新一轮」。
  const [expandedOverrides, setExpandedOverrides] = useState<Record<string, boolean>>({});

  useEffect(() => {
    const expected = JSON.stringify([rootId, taskId, nodeId, entryRefreshKey, runId]);
    onExecutorsChange?.(open && engineReady && !loading && !error && task && runs && runsKey === expected
      ? currentTaskExecutors(task, runId, runs) : []);
  }, [open, engineReady, loading, error, task, runs, runsKey, rootId, taskId, nodeId, entryRefreshKey, runId, onExecutorsChange]);

  if (!open) return null;

  // 引擎探测未完成时先显示加载，否则直连节点行会先闪一下再换成运行视图。
  if (!engineReady) {
    return (
      <div id="task-run-panel" data-testid="run-view-entry" style={panelStyle}>
        <div style={hintStyle}>{t("task.runTimeline.loading")}</div>
      </div>
    );
  }

  if (!runId && (error || engine === "unavailable" || engine === "workflow" || (projectManaged && !fallbackSessionKey))) {
    return <div id="task-run-panel" data-testid="run-view-entry" data-run-view-mode="project-status" style={panelStyle}>
      <ProjectExecutionStatus task={task} unavailable={Boolean(error || engine === "unavailable" || engine === "workflow")} />
    </div>;
  }

  if (!runId) {
    const status = taskStatus || "";
    return (
      <div id="task-run-panel" data-testid="run-view-entry" data-run-view-mode="direct" style={panelStyle}>
        <div data-testid="direct-node-run" style={nodeRowStyle}>
          <div style={nodeHeaderStyle}>
            <span style={{ ...nodeDotStyle, background: taskStatusFillColor(status) }} aria-hidden />
            <span style={nodeNameStyle}>{t("task.runTimeline.directNode")}</span>
            {status ? (
              <span style={{ ...statusStyle, color: taskStatusColor(status) }}>
                {taskStatusLabel(status, t)}
              </span>
            ) : null}
            {fallbackSessionKey ? (
              <button
                type="button"
                onClick={() => onOpenSession(fallbackSessionKey)}
                data-testid="direct-node-open-session"
                title={t("task.runTimeline.openSession")}
                aria-label={t("task.runTimeline.openSession")}
                style={sessionButtonStyle}
              >
                <SessionTypeIcon type="task" agent="" />
              </button>
            ) : null}
          </div>
        </div>
      </div>
    );
  }

  const groups = runHistoryGroups(runs);
  const latestRunId = groups.length > 0 ? groups[groups.length - 1].run.id : "";

  return (
    <div id="task-run-panel" data-testid="run-view-entry" style={panelStyle}>
      {task?.pending_reason ? <div data-testid="run-wait-reason" style={hintStyle}>{task.pending_reason}</div> : null}
      {launchRunEditor ? (
        <button
          type="button"
          data-testid="run-view-edit-untriggered"
          onClick={() => launchRunEditor({ rootId, taskId, nodeId })}
          style={editButtonStyle}
          title={t("task.runView.editUntriggered")}
        >
          {t("task.runView.editUntriggered")}
        </button>
      ) : null}
      {error ? <div style={{ fontSize: "12px", color: "var(--status-bad-text)" }}>{error}</div> : null}
      {runs !== null ? (
        groups.length === 0 ? (
        <RunTimeline nodeRuns={[]} />
        ) : (
          <div style={{ display: "flex", flexDirection: "column", gap: "8px" }}>
            {groups.map((group, index) => (
              <div key={group.run.id} data-testid={`run-round-${group.round}`}>
                <NodeSettingsContext.Provider value={{
                  agents: agents ?? [],
                  graph: group.run.graph,
                  readTail: group.run.id === runId ? readTail : undefined,
                  previews: group.run.id === runId ? previews : undefined,
                  save: group.run.id === runId ? async (node, patch) => {
                    await updateNodeSettings(rootId, taskId, nodeId, group.run, node, patch);
                    setNodeOpsNonce(n => n + 1);
                  } : undefined,
                }}>
                <RunGroupView
                  group={group}
                  taskStatus={taskStatus}
                  isLatest={index === groups.length - 1}
                  expanded={isRunGroupExpanded(expandedOverrides, group.run.id, latestRunId)}
                  onToggleExpanded={() =>
                    setExpandedOverrides((prev) => ({
                      ...prev,
                      [group.run.id]: !isRunGroupExpanded(prev, group.run.id, latestRunId),
                    }))
                  }
                  onOpenSession={onOpenSession}
                  onNodeSessionOperation={group.run.id === runId ? handleNodeSessionOperation : undefined}
                />
                </NodeSettingsContext.Provider>
              </div>
            ))}
          </div>
        )
      ) : !error && loading ? (
        <div style={hintStyle}>{t("task.runTimeline.loading")}</div>
      ) : null}
    </div>
  );
}

const panelStyle: React.CSSProperties = {
  display: "flex",
  flexDirection: "column",
  gap: "6px",
};

const hintStyle: React.CSSProperties = {
  fontSize: "11px",
  color: "var(--text-secondary)",
};

const nodeRowStyle: React.CSSProperties = {
  border: "1px solid var(--border-color)",
  borderRadius: "8px",
  background: "rgba(0,0,0,0.02)",
  padding: "8px 10px",
  minWidth: 0,
};

const nodeHeaderStyle: React.CSSProperties = {
  display: "flex",
  alignItems: "center",
  gap: "6px",
  minWidth: 0,
};

const nodeDotStyle: React.CSSProperties = {
  width: 8,
  height: 8,
  borderRadius: "50%",
  flexShrink: 0,
};

const nodeNameStyle: React.CSSProperties = {
  flex: "1 1 auto",
  minWidth: 0,
  fontSize: 12,
  fontWeight: 700,
  overflow: "hidden",
  textOverflow: "ellipsis",
  whiteSpace: "nowrap",
};

const statusStyle: React.CSSProperties = {
  fontSize: 11,
  fontWeight: 700,
  flexShrink: 0,
};

const sessionButtonStyle: React.CSSProperties = {
  marginLeft: "auto",
  border: "none",
  background: "transparent",
  padding: 0,
  cursor: "pointer",
  display: "inline-flex",
  alignItems: "center",
  flexShrink: 0,
};

const editButtonStyle: React.CSSProperties = {
  alignSelf: "flex-start",
  border: "1px solid var(--border-color)",
  background: "transparent",
  borderRadius: 6,
  padding: "3px 10px",
  fontSize: 11,
  cursor: "pointer",
  color: "var(--accent-color)",
};
