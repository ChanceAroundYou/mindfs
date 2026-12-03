import { useEffect, useState } from "react";
import { createPortal } from "react-dom";
import { AgentConfigPopover } from "./AgentConfigPopover";

function useNarrowViewport(maxWidth: number) {
  const query = `(max-width: ${maxWidth}px)`;
  const [narrow, setNarrow] = useState(
    () => typeof window !== "undefined" && typeof window.matchMedia === "function" && window.matchMedia(query).matches,
  );
  useEffect(() => {
    if (typeof window === "undefined" || typeof window.matchMedia !== "function") return;
    const media = window.matchMedia(query);
    const update = () => setNarrow(media.matches);
    update();
    media.addEventListener?.("change", update);
    return () => media.removeEventListener?.("change", update);
  }, [query]);
  return narrow;
}

// 「Agent 配置 / 供应商和模型」浮层：从 FileTree 的 ctx 里取数据与动作，
// 单独成文件是为了把 FileTreeHeaderOverlays 的编排体积留在硬线以内。
export function FileTreeAgentConfigOverlay({ ctx, embedded = false }: { ctx: Record<string, any>; embedded?: boolean }) {
  const {
    agentConfigFlow, agentConfigPopoverRef, agentConfigStep, agentConfigAgents, agentConfigAgent,
    agentConfigDetailTab, agentConfigShowProviderForm, agentConfigName, agentConfigFileSourcesBody,
    agentConfigEnvBody, agentAPIProviderName, agentAPIProviderBaseURL, agentAPIProviderAPIKey,
    agentConfigBackups, agentAPIProviders, selectedAgentConfigID, selectedAgentAPIProviderID,
    agentConfigConfirmMessage, agentConfigConfirmAction, agentConfigBusy, agentConfigRestartingAgent,
    agentConfigError, agentConfigNotice, agentConfigSyncStatus, agentConfigSyncBusy, retryAgentConfigSync,
    providerSyncBusy, providerTestBusyID, providerTestResults, syncAllAgentAPIProviderModels,
    testAgentAPIProviderModelNow, changeProviderTestModel, providerTestModels, agentCustomModelsState,
    chooseAgentForConfig, loadAgentConfigBackupDefaults, setAgentConfigDetailTab, setAgentConfigShowProviderForm,
    setAgentConfigName, setAgentConfigFileSourcesBody, setAgentConfigEnvBody, setAgentAPIProviderName,
    setAgentAPIProviderBaseURL, setAgentAPIProviderAPIKey, selectAgentConfigBackup, selectAgentAPIProvider,
    deleteSelectedAgentConfigBackup, deleteSelectedAgentAPIProvider, saveAgentAPIProvider,
    saveAgentConfigBackup, runAgentConfigSwitch, restartAgentFromConfigList, closeAgentConfigFlow,
  } = ctx;
  const narrow = useNarrowViewport(700);
  if (!agentConfigFlow) {
    return null;
  }
  const popover = (
    <AgentConfigPopover
        flow={agentConfigFlow}
        step={agentConfigStep}
        agents={agentConfigAgents}
        selectedAgent={agentConfigAgent}
        detailTab={agentConfigDetailTab}
        showProviderForm={agentConfigShowProviderForm}
        backupName={agentConfigName}
        fileSourcesBody={agentConfigFileSourcesBody}
        envBody={agentConfigEnvBody}
        apiProviderName={agentAPIProviderName}
        apiProviderBaseURL={agentAPIProviderBaseURL}
        apiProviderAPIKey={agentAPIProviderAPIKey}
        backups={agentConfigBackups}
        apiProviders={agentAPIProviders}
        selectedBackupID={selectedAgentConfigID}
        selectedAPIProviderID={selectedAgentAPIProviderID}
        confirmMessage={agentConfigConfirmMessage}
        busy={agentConfigBusy}
        restartingAgent={agentConfigRestartingAgent}
        error={agentConfigError}
        notice={agentConfigNotice}
        syncStatus={agentConfigSyncStatus}
        syncBusy={agentConfigSyncBusy}
        onRetrySync={() => {
          void retryAgentConfigSync();
        }}
        providerSyncBusy={providerSyncBusy}
        providerTestBusyID={providerTestBusyID}
        providerTestResults={providerTestResults}
        onSyncAllProviders={() => {
          void syncAllAgentAPIProviderModels();
        }}
        onTestProviderModel={(providerID, model) => {
          void testAgentAPIProviderModelNow(providerID, model);
        }}
        onProviderTestModelChange={changeProviderTestModel}
        providerTestModels={providerTestModels}
        customModels={agentCustomModelsState.models}
        customModelsBusy={agentCustomModelsState.busy}
        onAddCustomModel={(model) => {
          void agentCustomModelsState.add(model);
        }}
        onRemoveCustomModel={(model) => {
          void agentCustomModelsState.remove(model);
        }}
        onChooseAgent={(name) => {
          void chooseAgentForConfig(name);
          // 配置页自带新建备份，选中 Agent 后就把默认来源与环境变量取回来。
          void loadAgentConfigBackupDefaults(name);
        }}
        onDetailTabChange={(tab) => {
          setAgentConfigDetailTab(tab);
          // 新建备份的表单收起在同一页里，进配置页就先取默认值，展开时不再等待。
          if (tab === "config") {
            void loadAgentConfigBackupDefaults(agentConfigAgent);
          }
        }}
        onShowProviderFormChange={setAgentConfigShowProviderForm}
        onBackupNameChange={setAgentConfigName}
        onFileSourcesChange={setAgentConfigFileSourcesBody}
        onEnvBodyChange={setAgentConfigEnvBody}
        onAPIProviderNameChange={setAgentAPIProviderName}
        onAPIProviderBaseURLChange={setAgentAPIProviderBaseURL}
        onAPIProviderAPIKeyChange={setAgentAPIProviderAPIKey}
        onSelectedBackupChange={selectAgentConfigBackup}
        onSelectedAPIProviderChange={selectAgentAPIProvider}
        onDeleteBackup={(id) => {
          void deleteSelectedAgentConfigBackup(id);
        }}
        onDeleteAPIProvider={(id) => {
          void deleteSelectedAgentAPIProvider(id);
        }}
        onSaveBackup={() => {
          void saveAgentConfigBackup();
        }}
        onSaveProvider={() => {
          void saveAgentAPIProvider();
        }}
        onSwitch={() => {
          void runAgentConfigSwitch(false);
        }}
        onRestartAgent={restartAgentFromConfigList}
        onConfirm={() => {
          if (agentConfigConfirmAction === "backup") {
            void saveAgentConfigBackup(true);
            return;
          }
          void runAgentConfigSwitch(true);
        }}
        onCancel={closeAgentConfigFlow}
    />
  );
  // 手机上文件树面板只有半屏宽，绝对定位的浮层会被挤成一条窄条：
  // 改成 portal 到 body 的全屏面板，配置页和供应商列表才有正常的行宽。
  if (narrow && !embedded) {
    return createPortal(
      <div
        style={{
          position: "fixed",
          inset: 0,
          zIndex: 1200,
          display: "flex",
          flexDirection: "column",
          background: "var(--background-color, var(--panel-bg))",
          paddingTop: "var(--mindfs-safe-area-top, env(safe-area-inset-top, 0px))",
        }}
      >
        <div style={{ display: "flex", justifyContent: "flex-end", padding: "8px 12px 0" }}>
          <button
            type="button"
            onClick={closeAgentConfigFlow}
            style={{
              border: "1px solid var(--border-color)",
              borderRadius: "8px",
              background: "var(--menu-bg)",
              color: "var(--text-secondary)",
              fontSize: "12px",
              padding: "6px 12px",
              cursor: "pointer",
            }}
          >
            {ctx.t("common.close")}
          </button>
        </div>
        <div
          ref={agentConfigPopoverRef}
          style={{
            flex: 1,
            minHeight: 0,
            overflowY: "auto",
            padding: "8px 12px calc(12px + var(--mindfs-safe-area-bottom, env(safe-area-inset-bottom, 0px)))",
          }}
        >
          {popover}
        </div>
      </div>,
      document.body,
    );
  }
  return (
    <div
      ref={agentConfigPopoverRef}
      style={embedded ? { position: "relative", width: "100%" } : {
        position: "absolute",
        top: "calc(100% + 6px)",
        left: "8px",
        right: "3px",
        zIndex: 35,
      }}
    >
      {popover}
    </div>
  );
}