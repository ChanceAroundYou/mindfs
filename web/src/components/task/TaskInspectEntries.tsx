import React, { useCallback, useState } from "react";
import { useI18n } from "../../i18n/index";
import { ChevronIcon } from "../common/ChevronIcon";
import { RunViewEntry } from "./RunViewEntry";
import { SupervisionEntry } from "./SupervisionEntry";
import { TaskCompletionEntry } from "./TaskCompletionEntry";
import { useTaskCompletion } from "./useTaskCompletion";

// 任务详情里的两个只读入口：执行详情 + 监管记录。
//
// 用户要求（2026-11-21）：小胶囊始终存在于同一行；展开互斥——点开一个就
// 收起另一个；每个胶囊自己带人字箭头（展开时转 90°），一眼能看出当前展开的是哪个。
//
// 互斥靠这里唯一的一份 openSection 状态，不靠各子组件自己记 open：多个独立
// 布尔值一旦都能为 true，就会同时展开。子组件只负责面板内容，按钮不在里面。
//
// 完成证据（2026-12-04）：不再单独占一个胶囊。有完成记录时，验收项区块追加在
// 「执行详情」展开内容的末尾；没有记录就什么都不渲染。取数仍在这一层，因为
// 面板要不要出现取决于「有没有完成记录」（useTaskCompletion）。

export type TaskInspectEntriesProps = {
  rootId: string;
  taskId: string;
  nodeId?: string;
  nodeColor?: string | null;
  /** 任务头每次更新递增（父层传 task.updated_at）。 */
  refreshKey?: string;
  /** 直连对话任务的执行会话（任务主会话）。 */
  fallbackSessionKey?: string;
  /** 任务状态：直连节点行沿用任务级状态。 */
  agents?: import("../../shared/agentTypes").AgentStatus[];
  taskStatus?: string;
  task?: import("../../shared/taskTypes").KanbanTask;
  projectManaged?: boolean;
  onOpenSession: (sessionKey: string) => void;
  onExecutorsChange?: (executors: import("./taskExecutors").TaskExecutor[]) => void;
};

type InspectSection = "run" | "supervision";

export function TaskInspectEntries({
  rootId,
  taskId,
  nodeId,
  nodeColor,
  refreshKey,
  fallbackSessionKey,
  agents,
  taskStatus,
  task,
  projectManaged,
  onOpenSession,
  onExecutorsChange,
}: TaskInspectEntriesProps) {
  const { t } = useI18n();
  const [openSection, setOpenSection] = useState<InspectSection | null>(null);
  const completionState = useTaskCompletion(rootId, taskId, nodeId, refreshKey);

  const toggle = useCallback((section: InspectSection) => {
    setOpenSection((current) => (current === section ? null : section));
  }, []);

  const completion = completionState.completion;

  const style = nodeColor ? { ...containerStyle, "--accent-color": nodeColor } : containerStyle;
  return (
    <div data-testid="task-inspect-entries" style={style}>
      <div data-testid="task-inspect-row" role="group" style={rowStyle}>
        <InspectCapsule
          testId="run-view-toggle"
          controls="task-run-panel"
          label={t("task.runTimeline.advancedLabel")}
          open={openSection === "run"}
          onClick={() => toggle("run")}
        />
        <InspectCapsule
          testId="supervision-toggle"
          controls="task-supervision-panel"
          label={t("task.supervision.label")}
          open={openSection === "supervision"}
          onClick={() => toggle("supervision")}
        />
      </div>
      <RunViewEntry
        agents={agents}
        rootId={rootId}
        taskId={taskId}
        nodeId={nodeId}
        refreshKey={refreshKey}
        open={openSection === "run"}
        fallbackSessionKey={fallbackSessionKey}
        taskStatus={taskStatus}
        task={task}
        projectManaged={projectManaged}
        onOpenSession={onOpenSession}
        onExecutorsChange={onExecutorsChange}
      />
      <SupervisionEntry
        rootId={rootId}
        taskId={taskId}
        nodeId={nodeId}
        refreshKey={refreshKey}
        completion={completion}
        open={openSection === "supervision"}
      />
      {/* 完成证据不单独占胶囊：展开执行详情时追加在它末尾，没有记录就不渲染。 */}
      <TaskCompletionEntry
        completion={completion}
        loaded={completionState.loaded}
        loading={completionState.loading}
        error={completionState.error}
        open={openSection === "run"}
      />
    </div>
  );
}

type InspectCapsuleProps = {
  testId: string;
  controls: string;
  label: string;
  open: boolean;
  onClick: () => void;
};

function InspectCapsule({ testId, controls, label, open, onClick }: InspectCapsuleProps) {
  return (
    <button
      type="button"
      onClick={onClick}
      aria-expanded={open}
      aria-controls={controls}
      data-testid={testId}
      data-open={open ? "true" : "false"}
      style={{ ...capsuleStyle, ...(open ? capsuleOpenStyle : null) }}
    >
      <span>{label}</span>
      <ChevronIcon open={open} />
    </button>
  );
}

const containerStyle: React.CSSProperties = {
  display: "flex",
  flexDirection: "column",
  gap: "6px",
};

const rowStyle: React.CSSProperties = {
  display: "flex",
  alignItems: "center",
  gap: "6px",
  flexWrap: "wrap",
};

const capsuleStyle: React.CSSProperties = {
  display: "inline-flex",
  alignItems: "center",
  gap: "4px",
  border: "1px solid var(--border-color)",
  background: "transparent",
  color: "var(--text-secondary)",
  borderRadius: "999px",
  padding: "2px 10px",
  fontSize: "12px",
  lineHeight: "18px",
  cursor: "pointer",
  whiteSpace: "nowrap",
};

const capsuleOpenStyle: React.CSSProperties = {
  borderColor: "var(--accent-color)",
  color: "var(--text-primary)",
  fontWeight: 600,
};
