import React, { useState } from "react";
import { SESSION_HEALTH_EVENT } from "../../shared/sessionMaintenance";
import { NodeManagerPanel } from "../account/NodeManagerPanel";
import { AgentLifecyclePopover } from "./AgentConfigPopover";
import { FileTreeAgentConfigOverlay } from "./FileTreeAgentConfigOverlay";
import { FileTreeAgentConfigMenuButtons } from "./FileTreeAgentConfigMenuButtons";
import { FileTreeSettingsMenu } from "./FileTreeSettingsMenu";
import { FileTreeSendShortcutPopover } from "./FileTreeSendShortcutPopover";
import { SettingsPage } from "../settings/SettingsPage";
import { fileTreeMenuButtonStyle } from "./icons";

type FileTreeHeaderOverlaysProps = { ctx: Record<string, any> };

export function FileTreeHeaderOverlays({ ctx }: FileTreeHeaderOverlaysProps) {
  const [settingsOpen, setSettingsOpen] = useState(false);
  const { t,
    menuRef,
    isMenuOpen,
    setIsMenuOpen,
    setSendShortcutOpen,
    onOpenProjectAdd,
    onCreateRootStart,
    setNodeManagerOpen,
    openAgentConfigFlow,
    openAgentLifecycleFlow,
    isNativeApp,
    sortMode,
    onSortModeChange,
    fontSizePreferences,
    onFontSizePreferencesChange,
    gitDiffSideBySide,
    onGitDiffSideBySideChange,
    showEnterKeySendOption,
    enterKeySends,
    onEnterKeySendsChange,
    showSendShortcutOption,
    sendShortcut,
    openSendShortcut,
    newProjectMetaLocation,
    newProjectMetaLocationBusy,
    toggleNewProjectMetaLocation,
    projectAddOverlay,
    nodeManagerOpen,
    onNodeManagerRefresh,
    loadSessionNaming,
    loadIdleSessionResourceRelease,
    idleReleaseHours,
    idleReleaseBusy,
    idleReleaseError,
    setIdleReleaseHours,
    setIdleReleaseOpen,
    saveIdleSessionResourceRelease,
    agentConfigActionRowStyle,
    agentConfigSecondaryButtonStyle,
    agentConfigPrimaryButtonStyle,
    sendShortcutOpen,
    sendShortcutPopoverRef,
    sendShortcutDraft,
    sendShortcutError,
    saveSendShortcut,
    setSendShortcutDraft,
    setSendShortcutError,
    shortcutFromKeyboardEvent,
    formatSendShortcut,
    sessionNamingAgent,
    sessionNamingModel,
    sessionNamingAgents,
    sessionNamingBusy,
    sessionNamingDisabled,
    sessionNamingError,
    setSessionNamingAgent,
    setSessionNamingModel,
    setSessionNamingDisabled,
    setSessionNamingOpen,
    saveSessionNaming,
    AgentSelector,
    agentLifecycleOpen,
    agentLifecyclePopoverRef,
    agentLifecycleAgents,
    agentLifecycleBusy,
    agentLifecycleRunningAgent,
    agentLifecycleError,
    runAgentLifecycleCommand } = ctx;
  return <>
        <div ref={menuRef} style={{ position: "relative", flexShrink: 0 }}>
          <button
            type="button"
            onClick={() => {
              setIsMenuOpen((open: boolean) => {
                const nextOpen = !open;
                if (nextOpen) {
                  setSendShortcutOpen(false);
                }
                return nextOpen;
              });
            }}
            aria-label={t("fileTree.menu.open")}
            style={{
              width: "28px",
              height: "28px",
              borderRadius: "8px",
              border: "none",
              background: isMenuOpen ? "rgba(0, 0, 0, 0.06)" : "transparent",
              color: "var(--text-secondary)",
              display: "inline-flex",
              alignItems: "center",
              justifyContent: "center",
              cursor: "pointer",
              outline: "none",
            }}
          >
            <svg width="16" height="16" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
              <circle cx="12" cy="5" r="1.8" />
              <circle cx="12" cy="12" r="1.8" />
              <circle cx="12" cy="19" r="1.8" />
            </svg>
          </button>
          {isMenuOpen ? (
            <div
              style={{
                position: "absolute",
                top: "calc(100% + 6px)",
                right: 0,
                width: "var(--mindfs-file-menu-width, 182px)",
                maxWidth: "calc(100vw - 16px)",
                padding: "6px",
                borderRadius: "10px",
                border: "1px solid var(--border-color)",
                background: "var(--menu-bg)",
                boxShadow: "0 12px 30px rgba(15, 23, 42, 0.14)",
                zIndex: 20,
              }}
            >
                <button
                  type="button"
                  onClick={() => {
                    if (onOpenProjectAdd) {
                      onOpenProjectAdd();
                    } else {
                      onCreateRootStart?.();
                    }
                    setIsMenuOpen(false);
                  }}
                  style={{
                    width: "100%",
                    border: "none",
                    background: "transparent",
                    color: "var(--text-primary)",
                    borderRadius: "8px",
                    padding: "8px 10px",
                    display: "flex",
                    alignItems: "center",
                    gap: "8px",
                    textAlign: "left",
                    cursor: "pointer",
                    fontSize: "12px",
                  }}
                >
                  <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round">
                    <path d="M12 5v14" />
                    <path d="M5 12h14" />
                  </svg>
                  <span>{t("fileTree.addProject")}</span>
                </button>
                <div style={{ height: "1px", background: "var(--border-color)", margin: "6px 4px" }} />
                <button type="button" onClick={() => { setIsMenuOpen(false); setNodeManagerOpen(true); }} style={fileTreeMenuButtonStyle}>
                  <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round" strokeLinejoin="round">
                    <rect x="3" y="3" width="18" height="7" rx="2" />
                    <rect x="3" y="14" width="18" height="7" rx="2" />
                    <path d="M7 6.5h.01" />
                    <path d="M7 17.5h.01" />
                  </svg>
                  <span>{t("nodeManager.title")}</span>
                </button>
                <div style={{ height: "1px", background: "var(--border-color)", margin: "6px 4px" }} />
                <button
                  type="button"
                  onClick={() => {
                    setIsMenuOpen(false);
                    window.dispatchEvent(new CustomEvent(SESSION_HEALTH_EVENT));
                  }}
                  style={fileTreeMenuButtonStyle}
                >
                  <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                    <path d="M12 3c-3.6 1.6-6 4.6-6 8v5l-1 2h14l-1-2v-5c0-3.4-2.4-6.4-6-8Z" />
                    <path d="M9.5 19a2.5 2.5 0 0 0 5 0" />
                  </svg>
                  <span>{t("sessionHealth.menu")}</span>
                </button>
                <div style={{ height: "1px", background: "var(--border-color)", margin: "6px 4px" }} />
                <FileTreeAgentConfigMenuButtons
                  t={t}
                  openAgentConfigFlow={openAgentConfigFlow}
                  openAgentLifecycleFlow={openAgentLifecycleFlow}
                />
                <div style={{ height: "1px", background: "var(--border-color)", margin: "6px 4px" }} />
                <FileTreeSettingsMenu
                  t={t}
                  sortMode={sortMode}
                  onSortModeChange={onSortModeChange}
                  onOpenSettings={() => setSettingsOpen(true)}
                  onCloseMenu={() => setIsMenuOpen(false)}
                />
            </div>
          ) : null}
          {projectAddOverlay ? (
            <div
              style={{
                position: "absolute",
                top: "calc(100% + 6px)",
                right: 0,
                zIndex: 30,
              }}
            >
              {projectAddOverlay}
            </div>
          ) : null}
        </div>
        {nodeManagerOpen ? (
          <NodeManagerPanel
            onClose={() => setNodeManagerOpen(false)}
            onRefreshAll={onNodeManagerRefresh}
          />
        ) : null}
        <FileTreeAgentConfigOverlay ctx={ctx} />
        <FileTreeSendShortcutPopover
          sendShortcutOpen={sendShortcutOpen} sendShortcutPopoverRef={sendShortcutPopoverRef} sendShortcutDraft={sendShortcutDraft}
          sendShortcutError={sendShortcutError} setSendShortcutOpen={setSendShortcutOpen} setSendShortcutDraft={setSendShortcutDraft}
          setSendShortcutError={setSendShortcutError} shortcutFromKeyboardEvent={shortcutFromKeyboardEvent}
          formatSendShortcut={formatSendShortcut} saveSendShortcut={saveSendShortcut} t={t}
          agentConfigActionRowStyle={agentConfigActionRowStyle} agentConfigSecondaryButtonStyle={agentConfigSecondaryButtonStyle}
          agentConfigPrimaryButtonStyle={agentConfigPrimaryButtonStyle}
        />
        {agentLifecycleOpen ? (
          <div
            ref={agentLifecyclePopoverRef}
            style={{
              position: "absolute",
              top: "calc(100% + 6px)",
              left: "8px",
              right: "3px",
              zIndex: 35,
            }}
          >
            <AgentLifecyclePopover
              agents={agentLifecycleAgents}
              busy={agentLifecycleBusy}
              runningAgent={agentLifecycleRunningAgent}
              error={agentLifecycleError}
              onRun={(agent, action) => {
                void runAgentLifecycleCommand(agent, action);
              }}
            />
          </div>
        ) : null}
      {settingsOpen ? (
        <SettingsPage
          t={t}
          isNativeApp={isNativeApp}
          fontSizePreferences={fontSizePreferences}
          onFontSizePreferencesChange={onFontSizePreferencesChange}
          gitDiffSideBySide={gitDiffSideBySide}
          onGitDiffSideBySideChange={onGitDiffSideBySideChange}
          showEnterKeySendOption={showEnterKeySendOption}
          enterKeySends={enterKeySends}
          onEnterKeySendsChange={onEnterKeySendsChange}
          showSendShortcutOption={showSendShortcutOption}
          sendShortcut={sendShortcut}
          openSendShortcut={openSendShortcut}
          newProjectMetaLocation={newProjectMetaLocation}
          newProjectMetaLocationBusy={newProjectMetaLocationBusy}
          toggleNewProjectMetaLocation={toggleNewProjectMetaLocation}
          loadSessionNaming={loadSessionNaming}
          loadIdleSessionResourceRelease={loadIdleSessionResourceRelease}
          sessionNamingAgent={sessionNamingAgent}
          sessionNamingModel={sessionNamingModel}
          sessionNamingAgents={sessionNamingAgents}
          sessionNamingBusy={sessionNamingBusy}
          sessionNamingDisabled={sessionNamingDisabled}
          sessionNamingError={sessionNamingError}
          setSessionNamingAgent={setSessionNamingAgent}
          setSessionNamingModel={setSessionNamingModel}
          setSessionNamingDisabled={setSessionNamingDisabled}
          setSessionNamingOpen={setSessionNamingOpen}
          saveSessionNaming={saveSessionNaming}
          idleReleaseHours={idleReleaseHours}
          idleReleaseBusy={idleReleaseBusy}
          idleReleaseError={idleReleaseError}
          setIdleReleaseHours={setIdleReleaseHours}
          setIdleReleaseOpen={setIdleReleaseOpen}
          saveIdleSessionResourceRelease={saveIdleSessionResourceRelease}
          AgentSelector={AgentSelector}
          agentConfigActionRowStyle={agentConfigActionRowStyle}
          agentConfigSecondaryButtonStyle={agentConfigSecondaryButtonStyle}
          agentConfigPrimaryButtonStyle={agentConfigPrimaryButtonStyle}
          rowStyle={agentConfigActionRowStyle}
          onClose={() => setSettingsOpen(false)}
        />
      ) : null}
  </>;
}
