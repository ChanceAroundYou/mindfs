import React from "react";
import type { KanbanTask, PendingAskPayload } from "../../shared/taskTypes";
import { AskCard } from "../ask/AskCard";
import { useTaskPendingAsks } from "./useTaskPendingAsks";

export type TaskPendingAskCardProps = {
  task: KanbanTask;
  item?: PendingAskPayload;
  rootId: string;
  nodeId?: string;
  /** 回答成功后触发任务重拉：pending_asks 由后端投影，前端不本地改写。 */
  onAnswered?: () => void;
};

export function TaskPendingAskCard({ task, rootId, nodeId, item, onAnswered }: TaskPendingAskCardProps) {
  const { asks, answeringId, answerAsk } = useTaskPendingAsks({ task, rootId, nodeId });
  if (!asks.length) return null;
  return (
    <div data-testid="task-pending-asks">
      {(item ? [item] : asks).map((ask) => (
        <div key={ask.id} data-testid="task-pending-ask" data-ask-id={ask.id}
          data-kind={ask.kind || (ask.questions?.length ? "question" : "approval")} data-source={ask.source}>
          <AskCard
            ask={{ ...ask, root_id: rootId || task.root_id }}
            busy={!!answeringId}
            testIdPrefix="task-pending-ask"
            onAnswer={async (input) => {
              await answerAsk(ask, input);
              onAnswered?.();
            }}
          />
        </div>
      ))}
    </div>
  );
}
