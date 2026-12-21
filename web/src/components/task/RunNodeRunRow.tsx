import React from "react";
import { useI18n } from "../../i18n/index";
import { SessionTypeIcon } from "../common/SessionTypeIcon";
import type { NodeRunSnapshot } from "./runTimelineTypes";
import {
  formatNodeRunDuration,
  nodeRunDurationMs,
  nodeRunStatusColor,
  nodeRunStatusLabel,
} from "./runTimelineModel";
import { readablePayload } from "./runTimelinePayload";

// 运行时间线里的单个 NodeRun 行。
//
// 纯展示且刻意保持轻量：一行「状态点 + 节点名 + 状态 + 耗时 + 尝试次数 + 会话入口」，
// 下面是变更清单、验证字段或失败原因。审批按钮不在这里：审批统一走任务详情的
// pending_asks 卡片（计划 10.5），节点行只负责把用户指到会话转录。
//
// 任务 #87 第 3 条：节点输出里的自然语言段落（summary/result/message…）就是
// Router 回复的原文，再抄一遍只是噪音 —— 详情去会话里看。运行视图只保留回复里
// 没有的信息：耗时、第几次尝试、改了哪些东西、验证结果、失败原因、会话入口。

export type RunNodeRunRowProps = {
  nodeRun: NodeRunSnapshot;
  displayName: string;
  onOpenSession?: (sessionKey: string) => void;
};

export function RunNodeRunRow({ nodeRun, displayName, onOpenSession }: RunNodeRunRowProps) {
  const { t } = useI18n();
  const output = readablePayload(nodeRun.output);
  const errorText = nodeRun.error?.trim() || null;
  const hasOutput = output.text !== "" || output.items.length > 0 || output.fields.length > 0;
  const durationMs = nodeRunDurationMs(nodeRun);
  const durationText = durationMs === null ? "" : formatNodeRunDuration(durationMs, t);
  const showAttempt = (nodeRun.attempt ?? 1) > 1;

  return (
    <div
      data-testid={`node-run-${nodeRun.id}`}
      data-node-run-id={nodeRun.id}
      data-node-id={nodeRun.graph_node_id}
      data-status={nodeRun.status}
      style={rowStyle}
    >
      <div style={headerStyle}>
        <span
          aria-hidden="true"
          style={{ ...statusDotStyle, background: nodeRunStatusColor(nodeRun.status) }}
        />
        <span style={titleStyle}>{displayName}</span>
        {durationText ? (
          <span data-testid={`node-run-duration-${nodeRun.id}`} style={metaStyle}>
            {durationText}
          </span>
        ) : null}
        {showAttempt ? (
          <span data-testid={`node-run-attempt-${nodeRun.id}`} style={metaStyle}>
            {t("task.runTimeline.attempt", { n: nodeRun.attempt })}
          </span>
        ) : null}
        <span style={{ fontSize: 11, color: nodeRunStatusColor(nodeRun.status), flexShrink: 0 }}>
          {nodeRunStatusLabel(nodeRun.status, t)}
        </span>
        {nodeRun.session_key && onOpenSession ? (
          <button
            type="button"
            title={t("task.runTimeline.openSession")}
            aria-label={t("task.runTimeline.openSession")}
            data-testid={`open-session-${nodeRun.id}`}
            onClick={() => onOpenSession(nodeRun.session_key as string)}
            style={sessionButtonStyle}
          >
            {/* 与会话列表同一套图标（同一个组件）：会话类型图标 + 右下角 agent 角标。
                它表示「跳到会话」，不是「这是个工作流节点」。 */}
            <SessionTypeIcon type="task" agent={nodeRun.agent || ""} />
          </button>
        ) : null}
      </div>

      {hasOutput ? (
        <div data-testid={`node-run-output-${nodeRun.id}`} style={resultStyle}>
          {output.text ? <div style={bodyStyle}>{output.text}</div> : null}
          {output.items.length > 0 ? (
            <ul style={listStyle}>
              {output.items.map((item, index) => (
                <li key={index}>{item}</li>
              ))}
            </ul>
          ) : null}
          {output.fields.length > 0 ? (
            <div style={fieldListStyle}>
              {output.fields.map((field) => (
                <div key={field.key} style={fieldRowStyle}>
                  <span style={fieldKeyStyle}>{field.key}</span>
                  <span style={fieldValueStyle}>{field.value}</span>
                </div>
              ))}
            </div>
          ) : null}
        </div>
      ) : null}

      {errorText ? (
        <div role="alert" style={{ ...bodyStyle, color: nodeRunStatusColor("fail") }}>{errorText}</div>
      ) : null}
    </div>
  );
}

// ========== Styles ==========

const rowStyle: React.CSSProperties = {
  display: "flex",
  flexDirection: "column",
  gap: 4,
  padding: "6px 0",
  minWidth: 0,
};

const headerStyle: React.CSSProperties = {
  display: "flex",
  alignItems: "center",
  gap: 6,
  minWidth: 0,
};

const statusDotStyle: React.CSSProperties = {
  width: 7,
  height: 7,
  borderRadius: 999,
  flexShrink: 0,
};

const titleStyle: React.CSSProperties = {
  fontWeight: 600,
  fontSize: 13,
  color: "var(--text-color)",
  flex: "1 1 auto",
  minWidth: 0,
  overflowWrap: "anywhere",
};

const metaStyle: React.CSSProperties = {
  fontSize: 11,
  color: "var(--text-secondary)",
  flexShrink: 0,
  fontVariantNumeric: "tabular-nums",
};

// 会话入口是一枚图标按钮：只做「跳到这条会话」，文字留在 title / aria-label 里。
// 尺寸与会话列表的图标位一致（18px 定位盒），角标才不会跟着漂。
const sessionButtonStyle: React.CSSProperties = {
  border: "none",
  background: "transparent",
  padding: 0,
  cursor: "pointer",
  flexShrink: 0,
  display: "inline-flex",
  alignItems: "center",
  justifyContent: "center",
};

const resultStyle: React.CSSProperties = {
  display: "flex",
  flexDirection: "column",
  gap: 3,
  paddingLeft: 13,
  minWidth: 0,
};

const bodyStyle: React.CSSProperties = {
  fontSize: 12.5,
  lineHeight: 1.5,
  color: "var(--text-color)",
  whiteSpace: "pre-wrap",
  overflowWrap: "anywhere",
  wordBreak: "break-word",
};

const listStyle: React.CSSProperties = {
  margin: 0,
  paddingLeft: 16,
  fontSize: 12.5,
  lineHeight: 1.5,
  color: "var(--text-color)",
};

const fieldListStyle: React.CSSProperties = {
  display: "flex",
  flexDirection: "column",
  gap: 1,
};

const fieldRowStyle: React.CSSProperties = {
  display: "flex",
  gap: 6,
  fontSize: 11.5,
  lineHeight: 1.5,
  minWidth: 0,
};

const fieldKeyStyle: React.CSSProperties = {
  flexShrink: 0,
  fontWeight: 600,
  color: "var(--text-secondary)",
};

const fieldValueStyle: React.CSSProperties = {
  color: "var(--text-color)",
  overflowWrap: "anywhere",
  wordBreak: "break-word",
};
