import React from "react";
import type { I18nContextValue } from "../../i18n/index";
import { AgentLifecyclePopover } from "../file/AgentConfigPopover";

// 设置页只保留 Agent 的安装和更新；配置与供应商/模型已经合并到侧栏菜单的
// 单一「Agent 配置与模型」入口，这里再放一遍会让同一个功能出现两个入口。
export function AgentSettingsSection({ ctx, t }: { ctx: Record<string, any>; t: I18nContextValue["t"] }) {
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 12 }}>
      <div style={{ fontSize: 12, color: "var(--text-secondary)" }}>{t("settings.agentInstallDescription")}</div>
      <AgentLifecyclePopover
        agents={ctx.agentLifecycleAgents ?? []}
        busy={Boolean(ctx.agentLifecycleBusy)}
        runningAgent={ctx.agentLifecycleRunningAgent ?? ""}
        error={ctx.agentLifecycleError ?? ""}
        onRun={(agent, action) => {
          void ctx.runAgentLifecycleCommand?.(agent, action);
        }}
      />
    </div>
  );
}