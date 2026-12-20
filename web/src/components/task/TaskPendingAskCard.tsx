import React, { useState } from "react";
import { useI18n } from "../../i18n/index";
import type { KanbanTask, PendingAskPayload } from "../../shared/taskTypes";
import { AskUserQuestionCard } from "../session/AskUserQuestionCard";
import type { ToolCall } from "../../shared/sessionTypes";
import type { TaskPendingAsksState } from "./useTaskPendingAsks";
import { useTaskPendingAsks } from "./useTaskPendingAsks";

export type TaskPendingAskCardProps = {
  task: KanbanTask;
  rootId: string;
  nodeId?: string;
  /** 回答成功后触发任务重拉：pending_asks 由后端投影，前端不本地改写。 */
  onAnswered?: () => void;
};

/**
 * 任务详情里唯一的「等你回话」入口。
 *
 * 计划第十章 10.5：审批、Router 提问、Agent 提问、工具权限确认是同一个 Ask，
 * 只是来源不同。所以这里不再按 HumanGate / RouterAsk / NodeRun 分卡片，全部从
 * `task.pending_asks` 渲染，回答统一走 `POST .../pending-asks/{id}/answer`。
 *
 * 卡片只画后端还挂着的 ask：answered 与否由投影决定，前端不造收口状态。
 */
export function TaskPendingAskCard({ task, rootId, nodeId, onAnswered }: TaskPendingAskCardProps) {
  const { asks, answeringId, error, answerAsk } = useTaskPendingAsks({ task, rootId, nodeId });
  if (!asks.length) return null;
  return (
    <div data-testid="task-pending-asks">
      {asks.map((ask) => (
        <PendingAskRow
          key={ask.id}
          ask={ask}
          rootId={rootId}
          busy={answeringId === ask.id}
          error={error}
          answerAsk={answerAsk}
          onAnswered={onAnswered}
        />
      ))}
    </div>
  );
}

type PendingAskRowProps = {
  ask: PendingAskPayload;
  rootId: string;
  busy: boolean;
  error: string | null;
  answerAsk: TaskPendingAsksState["answerAsk"];
  onAnswered?: () => void;
};

function PendingAskRow({ ask, rootId, busy, error, answerAsk, onAnswered }: PendingAskRowProps) {
  const { t } = useI18n();
  // kind 缺省时按有无 questions 判：后端两种字段不一定同时给全。
  const kind = ask.kind || (ask.questions?.length ? "question" : "approval");

  if (kind === "question") {
    const toolCall: ToolCall = {
      callId: ask.tool_call_id || ask.id,
      title: ask.questions?.[0]?.question || "",
      status: "pending",
      kind: "ask_user",
      meta: { questions: ask.questions },
    };
    return (
      <div data-testid="task-pending-ask" data-ask-id={ask.id} data-kind={kind} data-source={ask.source}>
        <AskUserQuestionCard
          toolCall={toolCall}
          rootId={rootId}
          sessionKey={ask.session_key}
          active={!busy}
          onAnswer={({ answers }) => {
            void answerAsk(ask, { action: "answer", answers }).then(onAnswered).catch(() => undefined);
          }}
        />
        {error ? (
          <div data-testid="task-pending-ask-error" role="alert" style={errorStyle}>{error}</div>
        ) : null}
      </div>
    );
  }

  return <PendingApprovalAsk ask={ask} busy={busy} error={error} answerAsk={answerAsk} onAnswered={onAnswered} />;
}

function PendingApprovalAsk({
  ask,
  busy,
  error,
  answerAsk,
  onAnswered,
}: Omit<PendingAskRowProps, "rootId">) {
  const { t } = useI18n();
  const [note, setNote] = useState("");
  const summary = ask.action_summary || ask.node_id || ask.id;
  const decide = (action: "approve" | "reject") => {
    void answerAsk(ask, { action, note }).then(onAnswered).catch(() => undefined);
  };
  return (
    <div data-testid="task-pending-ask" data-ask-id={ask.id} data-kind={ask.kind || "approval"} data-source={ask.source}>
      <div style={summaryStyle}>{summary}</div>
      <label style={noteLabelStyle}>
        <span>{t("task.pendingAsk.noteLabel")}</span>
        <textarea
          data-testid="task-pending-ask-note"
          value={note}
          disabled={busy}
          rows={2}
          onChange={(event) => setNote(event.target.value)}
          placeholder={t("task.pendingAsk.notePlaceholder")}
          style={noteStyle}
        />
      </label>
      <div style={buttonRowStyle}>
        <button data-testid="task-pending-ask-approve" disabled={busy} onClick={() => decide("approve")} style={buttonStyle}>
          {busy ? t("task.approval.deciding") : t("task.approval.approve")}
        </button>
        <button data-testid="task-pending-ask-reject" disabled={busy} onClick={() => decide("reject")} style={buttonStyle}>
          {t("task.approval.reject")}
        </button>
      </div>
      {error ? (
          <div data-testid="task-pending-ask-error" role="alert" style={errorStyle}>{error}</div>
        ) : null}
    </div>
  );
}

const summaryStyle: React.CSSProperties = { fontSize: 12, marginBottom: 4 };
const noteLabelStyle: React.CSSProperties = { display: "block", fontSize: 11, color: "var(--text-secondary)" };
const noteStyle: React.CSSProperties = { width: "100%", fontSize: 12, marginTop: 2 };
const buttonRowStyle: React.CSSProperties = { display: "flex", gap: 6, marginTop: 6 };
const buttonStyle: React.CSSProperties = { fontSize: 12 };
const errorStyle: React.CSSProperties = { fontSize: 12, color: "var(--status-bad, #dc2626)" };