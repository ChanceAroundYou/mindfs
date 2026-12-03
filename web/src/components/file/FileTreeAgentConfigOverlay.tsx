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
// portal 到 body 的居中卡片（不是全屏页），宽度够用又不遮住整个界面。
  if (narrow && !embedded) {
    return createPortal(
      <div
        style={{
          position: "fixed",
          inset: 0,
          zIndex: 1200,
          display: "flex",
          alignItems: "center",
          justifyContent: "center",
          background: "rgba(15, 23, 42, 0.32)",
          padding:
            "calc(16px + var(--mindfs-safe-area-top, env(safe-area-inset-top, 0px))) 12px calc(16px + var(--mindfs-safe-area-bottom, env(safe-area-inset-bottom, 0px)))",
        }}
      >
        <div
          ref={agentConfigPopoverRef}
          style={{
            position: "relative",
            width: "100%",
            maxWidth: "520px",
            maxHeight: "100%",
            overflowY: "auto",
            borderRadius: "14px",
          }}
        >
          <button
            type="button"
            onClick={closeAgentConfigFlow}
            aria-label={ctx.t("common.close")}
            title={ctx.t("common.close")}
            style={{
              position: "absolute",
              top: "6px",
              right: "6px",
              zIndex: 1,
              width: "26px",
              height: "26px",
              border: "none",
              borderRadius: "13px",
              background: "transparent",
              color: "var(--text-secondary)",
              fontSize: "16px",
              lineHeight: "26px",
              padding: 0,
              cursor: "pointer",
            }}
          >
            ×
          </button>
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