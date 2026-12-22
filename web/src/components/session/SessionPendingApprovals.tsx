import React, { useMemo } from "react";
import { useI18n } from "../../i18n/index";
import { usePendingAsks } from "../../app/PendingAsksContext";
import { selectSessionPendingAsks } from "../../shared/pendingAskTypes";
import { AskCard } from "../ask/AskCard";

// 会话页的审批区：数据与全局待办同一份（按节点拉取），只筛当前会话的审批。
// 会话无关的审批留在全局待办，不会因为打开某个会话就消失。

export type SessionPendingApprovalsProps = {
  sessionKey?: string | null;
  rootId?: string | null;
  nodeId?: string | null;
};

export function SessionPendingApprovals({ sessionKey, rootId, nodeId }: SessionPendingApprovalsProps) {
  const { t } = useI18n();
  const { asks, answeringId, error, answerAsk } = usePendingAsks();
  const scoped = useMemo(
    () => selectSessionPendingAsks(asks, { sessionKey, rootId, nodeId }),
    [asks, sessionKey, rootId, nodeId],
  );
  if (!scoped.length) return null;

  return (
    <div data-testid="session-pending-approvals" style={wrapStyle}>
      <div style={titleStyle}>{t("task.pendingAsk.sessionTitle")}</div>
      {error ? (
        <div data-testid="session-pending-asks-error" role="alert" style={errorStyle}>
          {error}
        </div>
      ) : null}
      {scoped.map((ask) => (
        <div key={`${ask._nodeId || ""}:${ask.id}`} data-testid="session-pending-ask" data-ask-id={ask.id} style={itemStyle}>
          <AskCard
            ask={ask}
            busy={answeringId === ask.id}
            testIdPrefix="session-pending-ask"
            meta={ask._nodeName || ask._nodeId || undefined}
            onDecide={(action, note) => {
              void answerAsk(ask, { action, note }).catch(() => undefined);
            }}
          />
        </div>
      ))}
    </div>
  );
}

const wrapStyle: React.CSSProperties = {
  margin: "0 0 12px",
  padding: "10px 12px",
  borderRadius: 8,
  border: "1px solid var(--border-color)",
  background: "color-mix(in srgb, var(--accent-color) 5%, transparent)",
};
const titleStyle: React.CSSProperties = { fontSize: 12, fontWeight: 600, marginBottom: 6 };
const itemStyle: React.CSSProperties = { padding: "6px 0", borderTop: "1px solid var(--border-color)" };
const errorStyle: React.CSSProperties = { fontSize: 12, color: "var(--status-bad, #dc2626)", marginBottom: 4 };
