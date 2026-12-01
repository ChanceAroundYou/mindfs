import React from "react";
import { useI18n } from "../../i18n/index";
import type { I18nContextValue } from "../../i18n/types";
import { RunNodeRunRow } from "./RunNodeRunRow";
import { isWaitingHumanGate } from "./runTimelineModel";
import type { NodeRunSnapshot } from "./runTimelineTypes";
import { routerStepLabel, routerStepsForTurn } from "../../shared/taskComments";
import type { RouterRunProjectionPayload, RouterStepPayload } from "../../shared/taskComments";

export type { NodeRunSnapshot } from "./runTimelineTypes";

// 对话流里的运行结果：只回答「这次跑到哪、结果是什么」。
//
// 不再有 run id / 版本 / revision 标题，也没有「返回留言板」按钮——它就长在
// 对话流下面，折叠由外层入口负责。每行只保留节点名、状态、结果（可读文本/
// 变更清单/验证字段）、错误与人工审批动作，移动端一屏能看完。
//
// 展示层：不取数、不 import services、不发任何请求。session 跳转与 HumanGate
// 审批都通过回调交给父层（onOpenSession / onDecideGate）。

export type RunTimelineProps = {
  /** 该 run 下的 NodeRun 列表，按时间顺序（父层已排序）。 */
  nodeRuns?: NodeRunSnapshot[] | null;
  /** 节点 id → 显示名（来自 WorkflowRun.Graph 快照的节点名）；缺省时显示 node_id。 */
  nodeNames?: Record<string, string> | null;
  /** 节点 id → 节点类型（来自 WorkflowRun.Graph 快照）；审批入口只认 human_gate。 */
  nodeKinds?: Record<string, string> | null;
  /** session 跳转：父层负责打开会话（复用 onOpenSession）。 */
  onOpenSession?: (sessionKey: string) => void;
  /** HumanGate 决定：父层负责调用专用端点；缺省时视图保持纯只读。 */
  onDecideGate?: (nodeRun: NodeRunSnapshot, decision: "approve" | "reject") => void;
  /** 正在提交决定的 NodeRun id：两个按钮都禁用，避免重复点击。 */
  decidingNodeRunId?: string;
  /** Router event ledger projection for Run → segment → Agent Turn diagnostics. */
  trajectory?: RouterRunProjectionPayload | null;
};

export function RunTimeline({ nodeRuns, nodeNames, nodeKinds, onOpenSession, onDecideGate, decidingNodeRunId, trajectory }: RunTimelineProps) {
  const { t } = useI18n();
  const list: NodeRunSnapshot[] = Array.isArray(nodeRuns) ? nodeRuns : [];
  const segments = Array.isArray(trajectory?.segments) ? trajectory.segments : [];
  const turns = Array.isArray(trajectory?.turns) ? trajectory.turns : [];

  if (list.length === 0 && segments.length === 0 && turns.length === 0) {
    return (
      <div data-testid="run-timeline" data-drill-in="comment-run" style={containerStyle}>
        <div style={{ fontSize: 12, color: "var(--text-secondary)" }}>{t("task.runTimeline.empty")}</div>
      </div>
    );
  }

  return (
    <div data-testid="run-timeline" data-drill-in="comment-run" style={containerStyle}>
      {segments.length > 0 || turns.length > 0 ? (
        <div data-testid="run-trajectory" style={trajectoryStyle}>
          {segments.map((segment) => {
            const segmentTurns = turns.filter((turn) => turn.execution_segment === segment.id);
            return (
              <details key={segment.id} open data-testid={`execution-segment-${segment.id}`} style={segmentStyle}>
                <summary style={segmentSummaryStyle}>
                  <span style={segmentTitleStyle}>{nodeNames?.[segment.node_id] ?? segment.node_id}</span>
                  <span style={segmentMetaStyle}>{segment.status || trajectory?.status || "running"}</span>
                  {segment.agent ? <span style={segmentMetaStyle}>{segment.agent}</span> : null}
                  {segment.harness || segment.model ? (
                    <span style={segmentMetaStyle}>{[segment.harness, segment.model].filter(Boolean).join(" · ")}</span>
                  ) : null}
                </summary>
                {segmentTurns.length > 0 ? (
                  <ol style={turnListStyle}>
                    {segmentTurns.map((turn) => <AgentTurnRow key={turn.id} turn={turn} steps={routerStepsForTurn(trajectory?.steps, turn.id)} t={t} />)}
                  </ol>
                ) : null}
              </details>
            );
          })}
          {segments.length === 0 ? turns.map((turn) => <AgentTurnRow key={turn.id} turn={turn} steps={routerStepsForTurn(trajectory?.steps, turn.id)} t={t} />) : null}
        </div>
      ) : null}
      <ol style={listStyle}>
        {list.map((nodeRun) => (
          <li key={nodeRun.id}>
            <RunNodeRunRow
              nodeRun={nodeRun}
              displayName={nodeNames?.[nodeRun.node_id] ?? nodeRun.node_id}
              isGate={isWaitingHumanGate(nodeRun, nodeKinds)}
              deciding={decidingNodeRunId === nodeRun.id}
              onOpenSession={onOpenSession}
              onDecideGate={onDecideGate}
            />
          </li>
        ))}
      </ol>
    </div>
  );
}

function AgentTurnRow({ turn, steps, t }: { turn: RouterRunProjectionPayload["turns"][number]; steps: RouterStepPayload[]; t: I18nContextValue["t"] }) {
  return (
    <li>
      <details open data-testid={`agent-turn-${turn.id}`} style={turnStyle}>
        <summary style={turnSummaryStyle}>
          <span style={turnTitleStyle}>Agent Turn</span>
          <span style={segmentMetaStyle}>{turn.status || "running"}</span>
          {turn.agent ? <span style={segmentMetaStyle}>{turn.agent}</span> : null}
          {turn.harness || turn.model ? (
            <span style={segmentMetaStyle}>{[turn.harness, turn.model].filter(Boolean).join(" · ")}</span>
          ) : null}
        </summary>
        {steps.length > 0 ? (
          <ol style={stepListStyle} data-testid={`agent-turn-steps-${turn.id}`}>
            {steps.map((step) => <AgentStepRow key={step.step_id} step={step} turnId={turn.id} t={t} />)}
          </ol>
        ) : null}
        <details data-testid={`agent-turn-events-${turn.id}`} style={eventsStyle}>
          <summary style={eventSummaryStyle}>Events ({turn.event_ids?.length ?? 0})</summary>
          {turn.event_ids?.length ? (
            <ul style={eventListStyle}>
              {turn.event_ids.map((eventID) => <li key={eventID}>{eventID}</li>)}
            </ul>
          ) : null}
        </details>
      </details>
    </li>
  );
}

// Step 行只展示类型与序号；event_ids 是不透明的诊断数据，折叠后才可见。
function AgentStepRow({ step, turnId, t }: { step: RouterStepPayload; turnId: string; t: I18nContextValue["t"] }) {
  const eventIDs = Array.isArray(step.event_ids) ? step.event_ids : [];
  return (
    <li data-testid={`agent-step-${turnId}-${step.step_id}`} style={stepStyle}>
      <details data-testid={`agent-step-events-${turnId}-${step.step_id}`} style={eventsStyle}>
        <summary style={stepSummaryStyle}>
          <span style={stepLabelStyle}>{routerStepLabel(step.kind, t)}</span>
          {Number.isFinite(step.seq) && step.seq > 0 ? <span style={segmentMetaStyle}>#{step.seq}</span> : null}
          <span style={segmentMetaStyle}>Events ({eventIDs.length})</span>
        </summary>
        {eventIDs.length > 0 ? (
          <ul style={eventListStyle}>
            {eventIDs.map((eventID) => <li key={eventID}>{eventID}</li>)}
          </ul>
        ) : null}
      </details>
    </li>
  );
}

const containerStyle: React.CSSProperties = {
  display: "flex",
  flexDirection: "column",
  gap: 4,
  padding: "2px 0",
  minWidth: 0,
};

const listStyle: React.CSSProperties = {
  listStyle: "none",
  margin: 0,
  padding: 0,
  display: "flex",
  flexDirection: "column",
  gap: 2,
};

const trajectoryStyle: React.CSSProperties = {
  display: "flex",
  flexDirection: "column",
  gap: 4,
  borderBottom: "1px solid var(--border-color)",
  paddingBottom: 4,
};

const segmentStyle: React.CSSProperties = {
  border: "1px solid var(--border-color)",
  borderRadius: 6,
  padding: "2px 6px",
};

const segmentSummaryStyle: React.CSSProperties = {
  display: "flex",
  alignItems: "center",
  gap: 6,
  cursor: "pointer",
  minWidth: 0,
};

const segmentTitleStyle: React.CSSProperties = {
  fontSize: 12,
  fontWeight: 700,
  flex: "1 1 auto",
  minWidth: 0,
  overflow: "hidden",
  textOverflow: "ellipsis",
  whiteSpace: "nowrap",
};

const segmentMetaStyle: React.CSSProperties = {
  fontSize: 10,
  color: "var(--text-secondary)",
  flexShrink: 0,
};

const turnListStyle: React.CSSProperties = {
  listStyle: "none",
  margin: "4px 0 0",
  padding: 0,
  display: "flex",
  flexDirection: "column",
  gap: 3,
};

const turnStyle: React.CSSProperties = {
  padding: "2px 4px 2px 10px",
};

const stepListStyle: React.CSSProperties = {
  listStyle: "none",
  margin: "2px 0 0 12px",
  padding: 0,
  display: "flex",
  flexDirection: "column",
  gap: 1,
};

const stepStyle: React.CSSProperties = {
  paddingLeft: 6,
};

const stepSummaryStyle: React.CSSProperties = {
  display: "flex",
  alignItems: "center",
  gap: 6,
  fontSize: 10,
  cursor: "pointer",
};

const stepLabelStyle: React.CSSProperties = {
  fontWeight: 600,
  color: "var(--text-primary)",
};

const turnSummaryStyle: React.CSSProperties = {
  display: "flex",
  alignItems: "center",
  gap: 6,
  cursor: "pointer",
};

const turnTitleStyle: React.CSSProperties = {
  fontSize: 11,
  fontWeight: 600,
  flex: "1 1 auto",
};

const eventsStyle: React.CSSProperties = {
  margin: "2px 0 0 12px",
  color: "var(--text-secondary)",
};

const eventSummaryStyle: React.CSSProperties = {
  fontSize: 10,
  cursor: "pointer",
};

const eventListStyle: React.CSSProperties = {
  margin: "2px 0 0",
  paddingLeft: 18,
  fontSize: 10,
};
