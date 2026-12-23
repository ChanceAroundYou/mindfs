import React, { useState } from "react";
import { useI18n } from "../../i18n/index";
import type { PendingAskPayload } from "../../shared/taskTypes";
import type { PendingAskAnswerInput } from "../task/useTaskPendingAsks";
import { AskUserQuestionCard } from "../session/AskUserQuestionCard";

export type AskCardProps = {
  ask: PendingAskPayload;
  embedded?: boolean;
  busy?: boolean;
  error?: string | null;
  testIdPrefix?: string;
  meta?: React.ReactNode;
  onAnswer: (input: PendingAskAnswerInput) => Promise<unknown>;
};

export function AskCard({ ask, embedded, busy, error, testIdPrefix = "ask-card", meta, onAnswer }: AskCardProps) {
  const { t } = useI18n();
  const [note, setNote] = useState("");
  const approval = ask.kind ? ask.kind === "approval" : !ask.questions?.length;
  const approve = t("task.approval.approve");
  const reject = t("task.approval.reject");
  const questions = approval ? [{
    question: ask.action_summary || ask.action_kind || ask.node_id || ask.id,
    options: [{ label: approve }, { label: reject }],
  }] : ask.questions || [];

  return (
    <div data-testid={`${testIdPrefix}-card`} data-ask-id={ask.id}>
      {meta && <div style={{ fontSize: 11, color: "var(--text-secondary)" }}>{meta}</div>}
      {ask.action_reason && ask.action_reason !== ask.action_summary && <div style={{ fontSize: 12 }}>{ask.action_reason}</div>}
      <AskUserQuestionCard
        embedded={embedded}
        key={ask.id}
        toolCall={{ callId: "", title: "", status: "pending", kind: "ask_user", meta: { questions } }}
        rootId={ask.root_id}
        active={!busy}
        decision={approval ? { prefix: testIdPrefix, note, onNote: setNote } : undefined}
        onAnswer={async ({ answers }) => {
          if (approval) {
            if (answers.q_0 !== approve && answers.q_0 !== reject) throw new Error("Invalid decision");
            await onAnswer({ action: answers.q_0 === approve ? "approve" : "reject", note });
            return;
          }
          const byId = Object.fromEntries((ask.questions || []).map(({ id }, i) =>
            [id || `q_${i}`, answers[`q_${i}`]],
          ));
          await onAnswer({ action: "answer", answers: byId });
        }}
      />
      {error && <div role="alert">{error}</div>}
    </div>
  );
}
