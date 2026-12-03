import React from "react";
import { ProviderModelSelect } from "../agent/ProviderModelSelect";
import { useI18n } from "../../i18n/index";
import type { I18nContextValue } from "../../i18n/index";
import type { AgentAPIProvider, AgentConfigBackup, AgentConfigSyncResult, AgentStatus } from "../../shared/agentTypes";
import { TrashIcon } from "./icons";
import { AgentConfigLineEditor } from "./AgentConfigLineEditor";
import { AgentConfigAgentStep } from "./AgentConfigAgentStep";
import { AgentConfigProfileList } from "./AgentConfigProfileList";
import { AgentConfigSyncStatus } from "./AgentConfigSyncStatus";
import { AgentConfigCustomModels } from "./AgentConfigCustomModels";
import { AgentConfigProviderActions } from "./AgentConfigProviderActions";
import { AgentLifecyclePopover } from "./AgentLifecyclePopover";
import { agentConfigHarnessName, isCodexProfileAgent, switchableAgentConfigBackups } from "./agentConfigProfiles";
import {
  agentConfigActionRowStyle, agentConfigFieldStyle, agentConfigHintStyle,
  agentConfigIconButtonStyle, agentConfigInputStyle, agentConfigLabelStyle,
  agentConfigLineEditorStyle, agentConfigLineTextAreaStyle,
  agentConfigPrimaryButtonStyle, agentConfigSecondaryButtonStyle,
} from "./agentConfigStyles";
export { AgentLifecyclePopover } from "./AgentLifecyclePopover";
export { agentConfigActionRowStyle, agentConfigPrimaryButtonStyle, agentConfigSecondaryButtonStyle } from "./agentConfigStyles";

export type AgentConfigFlow = "config" | "provider";
export type AgentConfigStep = "agent" | "details" | "confirm";
// 「Agent 配置」流程只剩两个页签：配置（切换/备份/同步合一）与模型（供应商+模型）。
export type AgentConfigDetailTab = "config" | "models";

function tabLabel(tab: AgentConfigDetailTab, t: I18nContextValue["t"]): string {
  return tab === "models" ? t("agentConfig.tabModels") : t("agentConfig.tabConfig");
}

function detailTabButtonStyle(active: boolean, disabled: boolean): React.CSSProperties {
  return {
    border: "1px solid var(--border-color)",
    background: active ? "var(--selection-bg)" : "transparent",
    color: active ? "var(--accent-color)" : "var(--text-primary)",
    borderRadius: "8px",
    padding: "7px 8px",
    fontSize: "12px",
    fontWeight: 700,
    cursor: disabled ? "default" : "pointer",
  };
}

export function AgentConfigPopover({
  flow,
  step,
  agents,
  selectedAgent,
  detailTab,
  showProviderForm,
  backupName,
  fileSourcesBody,
  envBody,
  apiProviderName,
  apiProviderBaseURL,
  apiProviderAPIKey,
  backups,
  apiProviders,
  selectedBackupID,
  selectedAPIProviderID,
  confirmMessage,
  busy,
  restartingAgent,
  error,
  notice,
  syncStatus,
  syncBusy,
  providerSyncBusy,
  providerTestBusyID,
  providerTestResults,
  onSyncAllProviders,
  onTestProviderModel,
  onProviderTestModelChange,
  providerTestModels,
  customModels,
  customModelsBusy,
  onAddCustomModel,
  onRemoveCustomModel,
  onChooseAgent,
  onDetailTabChange,
  onShowProviderFormChange,
  onBackupNameChange,
  onFileSourcesChange,
  onEnvBodyChange,
  onAPIProviderNameChange,
  onAPIProviderBaseURLChange,
  onAPIProviderAPIKeyChange,
  onSelectedBackupChange,
  onSelectedAPIProviderChange,
  onDeleteBackup,
  onDeleteAPIProvider,
  onSaveBackup,
  onSaveProvider,
  onSwitch,
  onRetrySync,
  onRestartAgent,
  onConfirm,
  onCancel,
}: {
  flow: AgentConfigFlow;
  step: AgentConfigStep;
  agents: AgentStatus[];
  selectedAgent: string;
  detailTab: AgentConfigDetailTab;
  showProviderForm: boolean;
  backupName: string;
  fileSourcesBody: string;
  envBody: string;
  apiProviderName: string;
  apiProviderBaseURL: string;
  apiProviderAPIKey: string;
  backups: AgentConfigBackup[];
  apiProviders: AgentAPIProvider[];
  selectedBackupID: string;
  selectedAPIProviderID: string;
  confirmMessage: string;
  busy: boolean;
  restartingAgent: string;
  error: string;
  notice: string;
  syncStatus: AgentConfigSyncResult | null;
  syncBusy: boolean;
  providerSyncBusy: boolean;
  providerTestBusyID: string;
  providerTestResults: Record<string, string>;
  onSyncAllProviders: () => void;
  onTestProviderModel: (providerID: string, model: string) => void;
  onProviderTestModelChange: (providerID: string, model: string) => void;
  providerTestModels: Record<string, string>;
  customModels: string[];
  customModelsBusy: boolean;
  onAddCustomModel: (model: string) => void;
  onRemoveCustomModel: (model: string) => void;
  onChooseAgent: (name: string) => void;
  onDetailTabChange: (tab: AgentConfigDetailTab) => void;
  onShowProviderFormChange: (show: boolean) => void;
  onBackupNameChange: (value: string) => void;
  onFileSourcesChange: (value: string) => void;
  onEnvBodyChange: (value: string) => void;
  onAPIProviderNameChange: (value: string) => void;
  onAPIProviderBaseURLChange: (value: string) => void;
  onAPIProviderAPIKeyChange: (value: string) => void;
  onSelectedBackupChange: (value: string) => void;
  onSelectedAPIProviderChange: (value: string) => void;
  onDeleteBackup: (id: string) => void;
  onDeleteAPIProvider: (id: string) => void;
  onSaveBackup: () => void;
  onSaveProvider: () => void;
  onSwitch: () => void;
  onRetrySync: () => void;
  onRestartAgent?: (agentName: string) => void | Promise<void>;
  onConfirm: () => void;
  onCancel: () => void;
}) {
  const { t } = useI18n();
  const agentTitle = flow === "config"
    ? t("agentConfig.chooseConfigAgent")
    : t("agentConfig.chooseProviderAgent");
  const selectedAgentStatus = agents.find((item) => item.name === selectedAgent);
  const isCodex = isCodexProfileAgent(selectedAgent, selectedAgentStatus);
  const switchableBackups = switchableAgentConfigBackups(selectedAgent, selectedAgentStatus, backups);
  const selectedBackupIsSwitchable = switchableBackups.some((item) => item.id === selectedBackupID);
  const visibleAgents = flow === "provider"
    ? agents.filter((item) => item.supports_api_provider_switch)
    : agents;
  const harnessName = agentConfigHarnessName(selectedAgent, selectedAgentStatus);
  const harness = (syncStatus?.harnesses || []).find((item) => item.name === harnessName);
  // 旧版 worker 不返回 harnesses：Codex 仍按改造前行为显示同步状态，
  // 其他 harness 明说没有共享同步，不伪造入口。
  const harnessRegistryKnown = Array.isArray(syncStatus?.harnesses);
  const syncSupported = harness ? harness.available : !harnessRegistryKnown && isCodex;
  // 新建备份是同一页里的次要动作，默认收起；换 Agent 时清掉展开状态和半填表单。
  const [showBackupForm, setShowBackupForm] = React.useState(false);
  React.useEffect(() => {
    setShowBackupForm(false);
  }, [selectedAgent]);

  const renderConfigPage = () => (
    <>
      <div style={agentConfigFieldStyle}>
        <label style={agentConfigLabelStyle}>{t("agentConfig.currentConfig")}</label>
        <div style={{ display: "flex", flexDirection: "column", gap: "8px", maxHeight: "260px", overflow: "auto" }}>
          {busy ? (
            <div style={agentConfigHintStyle}>{t("agentConfig.loading")}</div>
          ) : switchableBackups.length === 0 ? (
            <div style={agentConfigHintStyle}>{t("agentConfig.noSwitchableConfig")}</div>
          ) : (
            <AgentConfigProfileList
              backups={switchableBackups}
              selectedID={selectedBackupID}
              busy={busy}
              onSelect={onSelectedBackupChange}
              onDelete={onDeleteBackup}
            />
          )}
        </div>
        <div style={agentConfigActionRowStyle}>
          <button
            type="button"
            disabled={busy || !selectedBackupIsSwitchable}
            onClick={onSwitch}
            style={agentConfigPrimaryButtonStyle(busy || !selectedBackupIsSwitchable)}
          >
            {t("agentConfig.switch")}
          </button>
        </div>
      </div>

      <div style={{ ...agentConfigFieldStyle, borderTop: "1px solid var(--border-color)", paddingTop: "10px" }}>
        <div style={agentConfigActionRowStyle}>
          <div style={{ flex: 1, minWidth: 0, fontWeight: 700, fontSize: "12px" }}>{t("agentConfig.newBackup")}</div>
          <button type="button" disabled={busy} onClick={() => setShowBackupForm((value) => !value)} style={agentConfigSecondaryButtonStyle(busy)}>
            {showBackupForm ? t("agentConfig.collapseBackup") : t("agentConfig.expandBackup")}
          </button>
        </div>
        {showBackupForm ? (
          <>
            <div style={agentConfigFieldStyle}>
              <label style={agentConfigLabelStyle}>{t("agentConfig.backupName")}</label>
              <input
                value={backupName}
                onChange={(event) => onBackupNameChange(event.target.value)}
                placeholder="work"
                style={agentConfigInputStyle}
              />
            </div>
            <div style={agentConfigFieldStyle}>
              <label style={agentConfigLabelStyle}>{t("agentConfig.fileSources")}</label>
              <AgentConfigLineEditor
                value={fileSourcesBody}
                onChange={onFileSourcesChange}
                placeholder={t("agentConfig.fileSourcePlaceholder")}
              />
            </div>
            <div style={agentConfigFieldStyle}>
              <label style={agentConfigLabelStyle}>{t("agentConfig.env")}</label>
              <AgentConfigLineEditor
                value={envBody}
                onChange={onEnvBodyChange}
                placeholder={t("agentConfig.envPlaceholder")}
              />
            </div>
            <div style={agentConfigActionRowStyle}>
              <button type="button" disabled={busy} onClick={onSaveBackup} style={agentConfigPrimaryButtonStyle(busy)}>
                {t("common.save")}
              </button>
            </div>
          </>
        ) : null}
      </div>

      {/* 同步被配置关闭时整段隐藏：没有开关可点，也不该占配置页的位置。 */}
      {syncStatus?.state === "disabled" ? null : (
        <div style={{ ...agentConfigFieldStyle, borderTop: "1px solid var(--border-color)", paddingTop: "10px" }}>
          <label style={agentConfigLabelStyle}>{t("agentConfig.sharedSync")}</label>
          {!syncSupported ? (
            <div style={{ ...agentConfigHintStyle, border: "1px solid var(--border-color)", borderRadius: "8px", padding: "8px" }}>
              <div style={{ fontWeight: 700 }}>{t("agentConfig.syncUnsupported", { agent: selectedAgent })}</div>
              {harness?.message ? <div style={{ marginTop: "3px", overflowWrap: "anywhere" }}>{harness.message}</div> : null}
            </div>
          ) : (
            <AgentConfigSyncStatus status={syncStatus} busy={syncBusy} onRetry={onRetrySync} />
          )}
        </div>
      )}

      <div style={agentConfigActionRowStyle}>
        <button type="button" disabled={busy} onClick={onCancel} style={agentConfigSecondaryButtonStyle(busy)}>
          {t("common.cancel")}
        </button>
      </div>
    </>
  );

  const renderConfigDetails = () => {
    const tabs: AgentConfigDetailTab[] = ["config"];
    if (selectedAgentStatus?.supports_api_provider_switch) tabs.push("models");
    return (
      <>
        {tabs.length > 1 ? (
          <div style={{ display: "grid", gridTemplateColumns: `repeat(${tabs.length}, minmax(0, 1fr))`, gap: "6px" }}>
            {tabs.map((tab) => {
              const active = detailTab === tab;
              return (
                <button
                  key={tab}
                  type="button"
                  disabled={busy}
                  onClick={() => onDetailTabChange(tab)}
                  style={detailTabButtonStyle(active, busy)}
                >
                  {tabLabel(tab, t)}
                </button>
              );
            })}
          </div>
        ) : null}
        {detailTab === "models" ? renderProviderDetails() : renderConfigPage()}
      </>
    );
  };

  const renderProviderDetails = () => (
    <>
      <AgentConfigCustomModels
        models={customModels}
        busy={customModelsBusy}
        onAdd={onAddCustomModel}
        onRemove={onRemoveCustomModel}
      />
      <AgentConfigProviderActions
        busy={busy}
        syncBusy={providerSyncBusy}
        hasProviders={apiProviders.length > 0}
        showForm={showProviderForm}
        onSyncAll={onSyncAllProviders}
        onToggleForm={onShowProviderFormChange}
      />
      {showProviderForm ? (
        <>
          <div style={agentConfigFieldStyle}>
            <label style={agentConfigLabelStyle}>{t("agentConfig.providerName")}</label>
            <input
              value={apiProviderName}
              onChange={(event) => onAPIProviderNameChange(event.target.value)}
              style={agentConfigInputStyle}
            />
          </div>
          <div style={agentConfigFieldStyle}>
            <label style={agentConfigLabelStyle}>Base URL</label>
            <input
              value={apiProviderBaseURL}
              onChange={(event) => onAPIProviderBaseURLChange(event.target.value)}
              style={agentConfigInputStyle}
            />
          </div>
          <div style={agentConfigFieldStyle}>
            <label style={agentConfigLabelStyle}>API Key</label>
            <input
              value={apiProviderAPIKey}
              type="password"
              onChange={(event) => onAPIProviderAPIKeyChange(event.target.value)}
              placeholder="sk-..."
              style={agentConfigInputStyle}
            />
          </div>
          <div style={agentConfigActionRowStyle}>
            <button type="button" disabled={busy} onClick={() => onShowProviderFormChange(false)} style={agentConfigSecondaryButtonStyle(busy)}>
              {t("common.cancel")}
            </button>
            <button type="button" disabled={busy} onClick={onSaveProvider} style={agentConfigPrimaryButtonStyle(busy)}>
              {t("agentConfig.validateAndSave")}
            </button>
          </div>
        </>
      ) : null}
      <div style={{ display: "flex", flexDirection: "column", gap: "8px", maxHeight: "260px", overflow: "auto" }}>
        {busy ? (
          <div style={agentConfigHintStyle}>{t("agentConfig.loading")}</div>
        ) : apiProviders.length === 0 ? (
          <div style={agentConfigHintStyle}>{t("agentConfig.noAPIProviders")}</div>
        ) : apiProviders.map((item) => {
          const selected = item.id === selectedAPIProviderID;
          const testBusy = providerTestBusyID === item.id;
          const testResult = providerTestResults[item.id] || "";
          const models = item.models || [];
          const official = item.kind === "official";
          const displayName = official ? t("agentConfig.officialProvider") : item.name;
          return (
            <div
              key={item.id}
              onClick={() => onSelectedAPIProviderChange(item.id)}
              style={{
                border: "1px solid var(--border-color)",
                background: selected ? "var(--selection-bg)" : "transparent",
                color: selected ? "var(--accent-color)" : "var(--text-primary)",
                borderRadius: "8px",
                padding: "6px 8px",
                textAlign: "left",
                cursor: "pointer",
              }}
            >
              <div style={{ display: "flex", alignItems: "center", gap: "8px" }}>
                <div title={displayName} style={{ minWidth: 0, flex: 1, fontSize: "12px", fontWeight: 600, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>{displayName}</div>
                {official ? null : (
                  <button
                    type="button"
                    aria-label={t("agentConfig.deleteAPIProvider", { name: item.name })}
                    title={t("common.delete")}
                    disabled={busy}
                    onClick={(event) => { event.stopPropagation(); onDeleteAPIProvider(item.id); }}
                    style={agentConfigIconButtonStyle(busy)}
                  >
                    <TrashIcon size={18} />
                  </button>
                )}
              </div>
              {official || item.localCredentialAvailable !== false ? null : (
                <div style={{ marginTop: "3px", fontSize: "10px", color: "var(--text-secondary)" }}>{t("agentConfig.providerMissingKey")}</div>
              )}
              {models.length > 0 ? (
                <div style={{ display: "flex", alignItems: "center", gap: "8px", marginTop: "4px", minWidth: 0, flexWrap: "wrap" }}>
                  <ProviderModelSelect
                    models={models}
                    value={providerTestModels[item.id] || models[0] || ""}
                    label={t("agentConfig.testModel", { name: item.name })}
                    onChange={(model) => onProviderTestModelChange(item.id, model)}
                    style={{ flex: "1 1 140px" }}
                  />
                  <button
                    type="button"
                    aria-label={t("agentConfig.testModel", { name: item.name })}
                    title={t("agentConfig.testModel", { name: item.name })}
                    disabled={busy || testBusy || item.localCredentialAvailable === false}
                    onClick={(event) => {
                      event.stopPropagation();
                      onTestProviderModel(item.id, providerTestModels[item.id] || models[0] || "");
                    }}
                    style={{ ...agentConfigSecondaryButtonStyle(busy || testBusy || item.localCredentialAvailable === false), flex: "0 0 auto", height: "22px", minHeight: 0, boxSizing: "border-box", padding: "0 8px", lineHeight: "18px", fontSize: "11px", whiteSpace: "nowrap" }}
                  >
                    {testBusy ? "…" : t("agentConfig.testModelShort")}
                  </button>
                </div>
              ) : null}
              {testResult ? (
                <div style={{ marginTop: "4px", fontSize: "11px", color: "var(--text-secondary)", whiteSpace: "normal", overflowWrap: "anywhere", wordBreak: "break-word" }}>
                  {testResult}
                </div>
              ) : null}
            </div>
          );
        })}
      </div>
      <div style={agentConfigActionRowStyle}>
        <button type="button" disabled={busy} onClick={onCancel} style={agentConfigSecondaryButtonStyle(busy)}>
          {t("common.cancel")}
        </button>
        <button
          type="button"
          disabled={busy || !selectedAPIProviderID}
          onClick={onSwitch}
          style={agentConfigPrimaryButtonStyle(busy || !selectedAPIProviderID)}
        >
          {t("agentConfig.switch")}
        </button>
      </div>
    </>
  );

  return (
    <div
      style={{
        width: "100%",
        padding: "10px",
        borderRadius: "12px",
        border: "1px solid var(--border-color)",
        background: "var(--menu-bg)",
        boxShadow: "0 12px 30px rgba(15, 23, 42, 0.14)",
        display: "flex",
        flexDirection: "column",
        gap: "10px",
      }}
    >
      {step === "agent" ? (
        <AgentConfigAgentStep
          title={agentTitle}
          agents={visibleAgents}
          busy={busy}
          selectedAgent={selectedAgent}
          restartingAgent={restartingAgent}
          onRestartAgent={onRestartAgent}
          onChooseAgent={onChooseAgent}
        />
      ) : step === "confirm" ? (
        <>
          <div style={{ ...agentConfigHintStyle, color: "#dc2626" }}>
            {confirmMessage || t("agentConfig.targetExists")}
          </div>
          <div style={agentConfigActionRowStyle}>
            <button type="button" disabled={busy} onClick={onCancel} style={agentConfigSecondaryButtonStyle(busy)}>
              {t("common.cancel")}
            </button>
            <button type="button" disabled={busy} onClick={onConfirm} style={agentConfigPrimaryButtonStyle(busy)}>
              {t("agentConfig.continue")}
            </button>
          </div>
        </>
      ) : flow === "config" ? (
        renderConfigDetails()
      ) : (
        renderProviderDetails()
      )}
      {notice ? <div style={{ ...agentConfigHintStyle, whiteSpace: "pre-line" }}>{notice}</div> : null}
      {error ? <div style={{ ...agentConfigHintStyle, color: "#dc2626" }}>{error}</div> : null}
    </div>
  );
}