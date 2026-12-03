import React from "react";
import type { I18nContextValue } from "../../i18n/index";
import { AgentLifecyclePopover } from "../file/AgentConfigPopover";

// 设置页只保留 Agent 的安装和更新；配置与供应商/模型已经合并到侧栏菜单的
// 单一「Agent 配置与模型」入口，这里再放一遍会让同一个功能出现两个入口。
export function AgentSettingsSection({ ctx, t }: { ctx: Record<string, any>; t: I18nContextValue["t"] }) {
  const loadAgents = ctx.loadAgentLifecycleAgents as (() => void) | undefined;
  const agents = Array.isArray(ctx.agentLifecycleAgents) ? (ctx.agentLifecycleAgents as unknown[]) : [];
  // 设置页自己拉一次目录：agentLifecycleAgents 过去只由文件树菜单的流程填充，
  // 直接渲染就会永远显示「暂无 Agent 配置」。只尝试一次，失败后由重试按钮接手。
  const requested = React.useRef(false);
  React.useEffect(() => {
    if (requested.current || agents.length > 0) return;
    requested.current = true;
    loadAgents?.();
  }, [agents.length, loadAgents]);

  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 12 }}>
      <AgentLifecyclePopover
        agents={agents as any}
        busy={Boolean(ctx.agentLifecycleBusy)}
        runningAgent={ctx.agentLifecycleRunningAgent ?? ""}
        error={ctx.agentLifecycleError ?? ""}
        embedded
        onRetry={() => {
          requested.current = true;
          loadAgents?.();
        }}
        onRun={(agent, action) => {
          void ctx.runAgentLifecycleCommand?.(agent, action);
        }}
      />
    </div>
  );
}