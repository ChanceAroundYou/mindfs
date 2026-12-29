import React from "react";
import { useI18n } from "../../i18n/index";
import type { ExchangeSender } from "../../shared/sessionTypes";

// CUSTOM(G-WN)：跨节点 agent 消息的来源徽标（M2 Task 8）。
// 人类消息（sender 为空）不渲染任何节点；agent 留言显示来源节点/会话与代理名。
export type AgentSenderBadgeProps = {
  sender?: ExchangeSender | null;
};

export function AgentSenderBadge({ sender }: AgentSenderBadgeProps): React.ReactElement | null {
  const { t } = useI18n();
  if (!sender) return null;
  const node = (sender.from_node || "").trim();
  const key = (sender.from_session_key || "").trim();
  const agent = (sender.from_agent || "").trim();
  const from = node && key ? `${node} / ${key}` : node || key;
  if (!from) return null;
  const label = agent ? t("session.agentSenderFrom", { sender: `${from} (${agent})` }) : t("session.agentSenderFrom", { sender: from });
  return <SessionMessageBadge title={from} testId="agent-sender-badge">{label}</SessionMessageBadge>;
}

export function SessionMessageBadge({ children, title, testId }: { children: React.ReactNode; title?: string; testId?: string }) {
  return (
    <span data-testid={testId} title={title} style={{ display: "inline-flex", alignItems: "center", alignSelf: "flex-end", maxWidth: "100%", overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap", fontSize: 11, lineHeight: "16px", padding: "0 6px", borderRadius: 8, border: "1px solid rgba(125, 125, 125, 0.35)", opacity: 0.85, marginBottom: 2 }}>{children}</span>
  );
}
