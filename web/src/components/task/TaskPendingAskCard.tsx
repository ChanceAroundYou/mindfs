import React from "react";
import { useI18n } from "../../i18n/index";
import type { KanbanTask, PendingAskPayload } from "../../shared/taskTypes";
import { AskUserQuestionCard } from "../session/AskUserQuestionCard";
import { AskCard } from "../ask/AskCard";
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

  return (
    <div data-testid="task-pending-ask" data-ask-id={ask.id} data-kind={ask.kind || "approval"} data-source={ask.source}>
      <AskCard
        ask={ask}
        busy={busy}
        error={error}
        testIdPrefix="task-pending-ask"
        onDecide={(action, note) => {
          void answerAsk(ask, { action, note }).then(onAnswered).catch(() => undefined);
        }}
      />
    </div>
  );
}

const errorStyle: React.CSSProperties = { fontSize: 12, color: "var(--status-bad, #dc2626)" };