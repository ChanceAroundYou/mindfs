import React, { useMemo } from "react";
import { useI18n } from "../../i18n/index";
import type { I18nContextValue, MessageKey } from "../../i18n";
import { RunGraphView } from "./RunGraphView";
import { RunTimeline } from "./RunTimeline";
import { formatNodeRunDuration, formatRunSummaryDuration, nodeRunStatusColor } from "./runTimelineModel";
import {
  buildRunGraphLayout,
  runAggregateStatus,
  runDoneCount,
  runDurationMs,
  runVersionLabel,
} from "./runGraphModel";
import type { RunHistoryGroup } from "./runTimelineModel";
import { ChevronDownSmallIcon } from "./taskIcons";

// 运行视图里的一轮：表头先回答「用了哪个工作流、这一轮走到哪」，下面给执行图。
//
// 这里的措辞是「本轮」而不是任务级状态：任务可以有多轮，也可能在会话里被继续
// 推进到完成，所以一轮的 cancelled/unknown 不能读成「任务失败/未完成」。
// 只有旧运行没有图快照时才退回时间线 —— 没有图可画时它是唯一的证据。

export type RunGroupViewProps = {
  group: RunHistoryGroup;
  /** 任务自己的状态（任务级结论）。用来解释「任务已完成、本轮未走完」。 */
  taskStatus?: string;
  /** 是否是最后一轮；只有最后一轮才需要和任务级结论对照。 */
  isLatest?: boolean;
  onOpenSession?: (sessionKey: string) => void;
  onDecideGate?: (nodeRun: RunHistoryGroup["nodeRuns"][number], decision: "approve" | "reject") => void;
  decidingNodeRunId?: string;
  /** 工作流级展开状态；未传时保持展开（单独渲染的旧调用方 / 快照测试）。 */
  expanded?: boolean;
  onToggleExpanded?: () => void;
};

const ROUND_STATUS_LABELS: Record<string, MessageKey> = {
  success: "task.runView.roundStatus.success",
  running: "task.runView.roundStatus.running",
  waiting_user: "task.runView.roundStatus.waiting",
  fail: "task.runView.roundStatus.fail",
  cancelled: "task.runView.roundStatus.cancelled",
  unknown: "task.runView.roundStatus.unknown",
  pending: "task.runView.roundStatus.pending",
};

export function RunGroupView({
  group,
  taskStatus,
  isLatest,
  onOpenSession,
  onDecideGate,
  decidingNodeRunId,
  expanded = true,
  onToggleExpanded,
}: RunGroupViewProps) {
  const { t } = useI18n();
  const { run, nodeRuns, nodeNames, nodeKinds } = group;
  const status = runAggregateStatus(run.graph, run.node_states, nodeRuns);
  const statusColor = nodeRunStatusColor(status);
  const statusKey = ROUND_STATUS_LABELS[status];
  const statusLabel = statusKey ? t(statusKey) : status;
  const { done, total } = runDoneCount(run.graph, run.node_states, nodeRuns);
  const version = runVersionLabel(run.version);
  // 后端会解析工作流身份，但旧后端/边控副本可能还没有这两个字段；版本 id
  // 本身就带 workflow id，前端按同一约定回退，前端不必等版本升级才能显示。
  const identity = versionIdentity(run.version);
  const workflowID = (run.workflow_id ?? "").trim() || identity.id;
  const source = (run.workflow_source ?? "").trim() || identity.source;
  const durationMs = runDurationMs(run, nodeRuns);
  const durationText =
    durationMs === null
      ? ""
      : expanded
        ? formatNodeRunDuration(durationMs, t)
        : formatRunSummaryDuration(durationMs, t);
  const hasGraph = (run.graph?.nodes?.length ?? 0) > 0;
  const parallelism = useMemo(() => buildRunGraphLayout(run.graph).maxParallel, [run.graph]);
  const taskDone = taskStatus === "success" || taskStatus === "approved";
  const roundUnfinished =
    status === "fail" || status === "cancelled" || status === "unknown" || status === "pending";
  // 收起态的一行摘要只回答「这一轮成了没有、跑了多久」：状态标签已经说明了
  // 结果，成功的轮次不再重复「N/N 节点完成」；并行宽度是展开后看图才关心的
  // 结构信息，未走完的轮次则要留下进度。
  const showProgress = total > 0 && (expanded || (status !== "success" && status !== "pending"));
  const metaParts: string[] = [];
  if (showProgress) metaParts.push(t("task.runView.summary", { done, total }));
  if (expanded && parallelism > 1) metaParts.push(t("task.runView.parallel", { n: parallelism }));
  if (durationText) metaParts.push(durationText);
  const metaText = metaParts.join(" · ");

  return (
    <div data-testid={`run-group-${run.id}`} style={containerStyle}>
      <button
        type="button"
        data-testid={`run-group-toggle-${run.id}`}
        aria-expanded={expanded}
        aria-label={t(expanded ? "task.runView.collapseWorkflow" : "task.runView.expandWorkflow")}
        title={t(expanded ? "task.runView.collapseWorkflow" : "task.runView.expandWorkflow")}
        onClick={onToggleExpanded}
        style={{ ...headerStyle, ...headerButtonStyle }}
      >
        <span
          style={{ ...chevronStyle, transform: expanded ? "rotate(0deg)" : "rotate(-90deg)" }}
          aria-hidden
        >
          <ChevronDownSmallIcon />
        </span>
        <span style={{ ...dotStyle, background: statusColor }} aria-hidden />
        <span data-testid="run-workflow-name" style={titleStyle}>
          {workflowName(run.workflow_name, workflowID, source, t)}
        </span>
        {version ? <span style={chipStyle}>{version}</span> : null}
        <span data-testid="run-workflow-status" style={{ ...statusStyle, color: statusColor }}>
          {statusLabel}
        </span>
      </button>

      {metaText ? (
        <div style={metaStyle}>{metaText}</div>
      ) : null}

      {expanded ? (
        <>
          {isLatest && taskDone && roundUnfinished ? (
            <div data-testid="run-round-note" style={hintStyle}>
              {t("task.runView.taskDoneRoundUnfinished")}
            </div>
          ) : null}

          {hasGraph ? (
            <RunGraphView
              graph={run.graph}
              nodeStates={run.node_states}
              nodeRuns={nodeRuns}
              nodeNames={nodeNames}
              nodeKinds={nodeKinds}
              onOpenSession={onOpenSession}
              onDecideGate={onDecideGate}
              decidingNodeRunId={decidingNodeRunId}
            />
          ) : (
            <RunTimeline
              nodeRuns={nodeRuns}
              nodeNames={nodeNames}
              nodeKinds={nodeKinds}
              trajectory={group.trajectory}
              onOpenSession={onOpenSession}
              decidingNodeRunId={decidingNodeRunId}
              onDecideGate={onDecideGate}
            />
          )}
        </>
      ) : null}
    </div>
  );
}

// 工作流显示名：自定义名字优先；没有名字时用 id（去掉通用的 workflow- 前缀）；
// 临时执行与旧 Run 各自给一句可读的兜底，不把内部 id 直接糊到表头。
function workflowName(
  name: string | undefined,
  id: string | undefined,
  source: string | undefined,
  t: I18nContextValue["t"],
): string {
  const cleanName = (name ?? "").trim();
  const cleanID = (id ?? "").trim();
  if (cleanName && cleanName !== cleanID) return cleanName;
  if (cleanID && cleanID !== "adhoc") return cleanID.replace(/^workflow-/, "");
  if (source === "adhoc" || cleanID === "adhoc") return t("task.runView.adhocWorkflow");
  return t("task.runView.unknownWorkflow");
}

function versionIdentity(version: string | undefined): { id: string; source: string } {
  const raw = (version ?? "").trim();
  if (!raw) return { id: "", source: "" };
  if (raw.startsWith("adhoc:")) return { id: "adhoc", source: "adhoc" };
  const idx = raw.lastIndexOf(":");
  return { id: idx > 0 ? raw.slice(0, idx) : raw, source: "published" };
}

const containerStyle: React.CSSProperties = {
  display: "flex",
  flexDirection: "column",
  gap: 4,
  minWidth: 0,
};

const headerStyle: React.CSSProperties = {
  display: "flex",
  alignItems: "center",
  gap: 6,
  minWidth: 0,
};

const headerButtonStyle: React.CSSProperties = {
  width: "100%",
  padding: 0,
  border: "none",
  background: "transparent",
  font: "inherit",
  color: "inherit",
  textAlign: "left",
  cursor: "pointer",
};

const chevronStyle: React.CSSProperties = {
  display: "inline-flex",
  alignItems: "center",
  color: "var(--text-secondary)",
  flexShrink: 0,
  transition: "transform 120ms ease",
};

const dotStyle: React.CSSProperties = {
  width: 8,
  height: 8,
  borderRadius: "50%",
  flexShrink: 0,
};

const titleStyle: React.CSSProperties = {
  fontSize: 12,
  fontWeight: 700,
  color: "var(--text-color)",
  minWidth: 0,
  overflow: "hidden",
  textOverflow: "ellipsis",
  whiteSpace: "nowrap",
};

const chipStyle: React.CSSProperties = {
  fontSize: 9,
  color: "var(--text-secondary)",
  border: "1px solid var(--border-color)",
  borderRadius: 4,
  padding: "0 4px",
  flexShrink: 0,
};

const statusStyle: React.CSSProperties = {
  marginLeft: "auto",
  fontSize: 11,
  fontWeight: 700,
  flexShrink: 0,
};

const metaStyle: React.CSSProperties = {
  fontSize: 10,
  color: "var(--text-secondary)",
};

const hintStyle: React.CSSProperties = {
  fontSize: 10,
  color: "var(--text-secondary)",
};