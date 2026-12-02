import React, { useMemo, useState } from "react";
import { taskStatusColor, taskStatusLabel } from "../../app/appTask";
import { useI18n } from "../../i18n/index";
import type { I18nContextValue } from "../../i18n/types";
import { RunGraphView } from "./RunGraphView";
import { RunTimeline } from "./RunTimeline";
import {
  buildRunGraphLayout,
  runAggregateStatus,
  runDoneCount,
  runDurationMs,
  runVersionLabel,
} from "./runGraphModel";
import type { RunHistoryGroup } from "./runTimelineModel";

// 运行视图里的一轮：表头先回答「用了哪个工作流、走到哪」，下面默认给执行图，
// 时间线降为第二视图（排查顺序、事件时仍要看）。
//
// 这里只做布局与切换，取数/审批仍由 RunViewEntry 与父层负责；RunTimeline 保持
// 原样，不把状态/版本塞回它 —— 它只是「顺序」这一种视图。

export type RunGroupViewProps = {
  group: RunHistoryGroup;
  onOpenSession?: (sessionKey: string) => void;
  onDecideGate?: (nodeRun: RunHistoryGroup["nodeRuns"][number], decision: "approve" | "reject") => void;
  decidingNodeRunId?: string;
};

export function RunGroupView({ group, onOpenSession, onDecideGate, decidingNodeRunId }: RunGroupViewProps) {
  const { t } = useI18n();
  const { run, nodeRuns, nodeNames, nodeKinds } = group;
  const status = runAggregateStatus(run.graph, run.node_states, nodeRuns);
  const statusColor = taskStatusColor(status);
  const { done, total } = runDoneCount(run.graph, run.node_states, nodeRuns);
  const version = runVersionLabel(run.version);
  // 后端会解析工作流身份，但旧后端/边控副本可能还没有这两个字段；版本 id
  // 本身就带 workflow id，前端按同一约定回退，前端不必等版本升级才能显示。
  const identity = versionIdentity(run.version);
  const workflowID = (run.workflow_id ?? "").trim() || identity.id;
  const source = (run.workflow_source ?? "").trim() || identity.source;
  const durationMs = runDurationMs(run, nodeRuns);
  const durationText = durationMs === null ? "" : formatDuration(durationMs, t);
  const hasGraph = (run.graph?.nodes?.length ?? 0) > 0;
  const parallelism = useMemo(() => buildRunGraphLayout(run.graph).maxParallel, [run.graph]);
  const [view, setView] = useState<"graph" | "timeline">(hasGraph ? "graph" : "timeline");

  return (
    <div data-testid={`run-group-${run.id}`} style={containerStyle}>
      <div style={headerStyle}>
        <span style={{ ...dotStyle, background: statusColor }} aria-hidden />
        <span data-testid="run-workflow-name" style={titleStyle}>
          {workflowName(run.workflow_name, workflowID, source, t)}
        </span>
        {version ? <span style={chipStyle}>{version}</span> : null}
        {source === "published" ? (
          <span style={chipStyle}>{t("task.runView.source.published")}</span>
        ) : null}
        <span data-testid="run-workflow-status" style={{ ...statusStyle, color: statusColor }}>
          {taskStatusLabel(status, t)}
        </span>
      </div>

      <div style={metaStyle}>
        {total > 0 ? t("task.runView.summary", { done, total }) : null}
        {parallelism > 1 ? ` · ${t("task.runView.parallel", { n: parallelism })}` : null}
        {durationText ? ` · ${durationText}` : null}
      </div>

      {hasGraph ? (
        <div role="tablist" style={tabsStyle}>
          <TabButton
            active={view === "graph"}
            testID="run-view-tab-graph"
            label={t("task.runView.graph")}
            onClick={() => setView("graph")}
          />
          <TabButton
            active={view === "timeline"}
            testID="run-view-tab-timeline"
            label={t("task.runView.timeline")}
            onClick={() => setView("timeline")}
          />
        </div>
      ) : null}

      {view === "graph" && hasGraph ? (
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
    </div>
  );
}

function TabButton({ active, testID, label, onClick }: { active: boolean; testID: string; label: string; onClick: () => void }) {
  return (
    <button
      type="button"
      role="tab"
      aria-selected={active}
      data-testid={testID}
      onClick={onClick}
      style={{ ...tabStyle, ...(active ? tabActiveStyle : null) }}
    >
      {label}
    </button>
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

function formatDuration(ms: number, t: I18nContextValue["t"]): string {
  const seconds = Math.max(1, Math.round(ms / 1000));
  if (seconds < 60) return t("task.runTimeline.durationSeconds", { n: seconds });
  return t("task.runTimeline.durationMinutes", { m: Math.floor(seconds / 60), s: seconds % 60 });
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

const tabsStyle: React.CSSProperties = {
  display: "flex",
  gap: 4,
  marginTop: 2,
};

const tabStyle: React.CSSProperties = {
  border: "1px solid var(--border-color)",
  background: "transparent",
  color: "var(--text-secondary)",
  borderRadius: 999,
  padding: "1px 8px",
  fontSize: 10,
  cursor: "pointer",
};

const tabActiveStyle: React.CSSProperties = {
  color: "var(--text-color)",
  borderColor: "var(--accent-color)",
  fontWeight: 700,
};