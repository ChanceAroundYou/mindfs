import React from "react";
import type { I18nContextValue } from "../../i18n/index";
import { AgentLifecyclePopover } from "../file/AgentConfigPopover";

// 设置页只保留 Agent 的安装和更新；配置与供应商/模型已经合并到侧栏菜单的
// 单一「Agent 配置与模型」入口，这里再放一遍会让同一个功能出现两个入口。
export function AgentSettingsSection({ ctx, t, onClose }: { ctx: Record<string, any>; t: I18nContextValue["t"]; onClose?: () => void }) {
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
          // 安装/更新命令会切到后台抽屉（终端）执行；抽屉挂在 app 壳内，层级上
          // 永远压不过 body 上的设置页浮层，所以命令真正派发成功后收起设置页，
          // 让用户直接看到执行中的终端。失败时保留设置页并展示错误。
          void Promise.resolve(ctx.runAgentLifecycleCommand?.(agent, action)).then((started) => {
            if (started) onClose?.();
          });
        }}
      />
    </div>
  );
}