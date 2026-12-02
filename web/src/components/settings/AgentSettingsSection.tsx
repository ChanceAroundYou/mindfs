import React from "react";
import type { I18nContextValue } from "../../i18n/index";
import { AgentLifecyclePopover } from "../file/AgentConfigPopover";
import { FileTreeAgentConfigOverlay } from "../file/FileTreeAgentConfigOverlay";

// 设置页里的单一 Agent 入口：配置（切换/备份/同步）、供应商与模型、
// 安装和更新三个面板共用一份 ctx，避免侧栏再出现三个重叠入口。
type AgentPane = "config" | "provider" | "install";

const PANES = [
  { value: "config", labelKey: "fileTree.agentConfig" },
  { value: "provider", labelKey: "fileTree.agentProviders" },
  { value: "install", labelKey: "fileTree.agentInstallUpdate" },
] as const satisfies Array<{ value: AgentPane; labelKey: string }>;

export function AgentSettingsSection({ ctx, t }: { ctx: Record<string, any>; t: I18nContextValue["t"] }) {
  const [pane, setPane] = React.useState<AgentPane>("config");
  const { agentConfigFlow, openAgentConfigFlow } = ctx;

  React.useEffect(() => {
    if (pane === "install") return;
    if (agentConfigFlow !== pane) openAgentConfigFlow(pane);
  }, [pane, agentConfigFlow, openAgentConfigFlow]);

  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 12 }}>
      <div
        role="tablist"
        aria-label={t("fileTree.agentConfig")}
        style={{ display: "flex", gap: 4, padding: 3, border: "1px solid var(--border-color)", borderRadius: 10, background: "var(--content-bg)" }}
      >
        {PANES.map((item) => {
          const active = pane === item.value;
          return (
            <button
              key={item.value}
              type="button"
              role="tab"
              aria-selected={active}
              onClick={() => setPane(item.value)}
              style={{
                flex: 1,
                border: "none",
                borderRadius: 8,
                padding: "7px 8px",
                fontSize: 12,
                fontWeight: active ? 700 : 500,
                color: active ? "var(--accent-color)" : "var(--text-secondary)",
                background: active ? "var(--selection-bg)" : "transparent",
                cursor: "pointer",
              }}
            >
              {t(item.labelKey)}
            </button>
          );
        })}
      </div>
      {pane === "install" ? (
        <AgentLifecyclePopover
          agents={ctx.agentLifecycleAgents ?? []}
          busy={Boolean(ctx.agentLifecycleBusy)}
          runningAgent={ctx.agentLifecycleRunningAgent ?? ""}
          error={ctx.agentLifecycleError ?? ""}
          onRun={(agent, action) => {
            void ctx.runAgentLifecycleCommand?.(agent, action);
          }}
        />
      ) : (
        <FileTreeAgentConfigOverlay ctx={ctx} embedded />
      )}
    </div>
  );
}