import type { RefObject } from "react";
import { ModeSelector, type SessionMode } from "../agent/ModeSelector";
import { AgentSelector } from "../agent/AgentSelector";
import type { AgentStatus, ShellStatus } from "../../shared/agentTypes";
import { getAgentDefaults, strip1MSuffix, resolveEffortOnSwitch, resolveLongContextOnSwitch } from "./modelUtils";
import { appAccentHexToRgba } from "../../shared/actionBarUtils";
import { SessionRing } from "./SessionRing";
import { ShellSelector } from "./ShellSelector";
import { CancelIcon, PlusIcon, SendIcon, SpinnerIcon } from "./composerIcons";
import type { PendingAttachment } from "./AttachmentsArea";
import type { SessionInfo } from "./actionTypes";
import type { MessageKey } from "../../i18n/index";

export type ActionBarControlsProps = {
  isMobile: boolean;
  isMultiLine: boolean;
  hasBoundSession: boolean;
  canOpenSessionDrawer: boolean;
  sessionDrawerOpen: boolean;
  detachedBoundSession: boolean;
  accentColorRaw: string;
  accentHex: string;
  currentSession: SessionInfo | null | undefined;
  currentRootId: string | null | undefined;
  onSessionClick?: () => void;
  onDraggingChange: (dragging: boolean) => void;
  onNewSession?: () => void;
  resetForNewSession: () => void;
  onSelectProject?: (rootId: string) => void;
  onSelectSession?: (session: any) => void;
  mode: SessionMode;
  setMode: (mode: SessionMode) => void;
  isModeLocked: boolean;
  setModeSelectorOpen: (open: boolean) => void;
  agent: string;
  model: string;
  agentMode: string;
  effort: string;
  longContext: boolean;
  fastService: "" | "on" | "off";
  agents: AgentStatus[];
  setAgent: (agent: string) => void;
  setModel: (model: string) => void;
  setAgentMode: (mode: string) => void;
  setEffort: (effort: string) => void;
  setFastService: (fastService: "" | "on" | "off") => void;
  setLongContext: (enabled: boolean) => void;
  setAgents: (agents: AgentStatus[]) => void;
  onAgentRestart: (agent: string) => Promise<void>;
  onExplicitModelSelect?: (agent: string, model: string) => void | Promise<void>;
  onAgentLogin?: (agent: string) => void | Promise<void>;
  isSelectedAgentUnavailable: boolean;
  setAgentSelectorOpen: (open: boolean) => void;
  shell: string;
  shells: ShellStatus[];
  setShell: (shell: string) => void;
  sending: boolean;
  pendingAttachments: PendingAttachment[];
  attachmentInputRef: RefObject<HTMLInputElement | null>;
  appendPendingAttachments: (files: File[]) => void;
  showCancel: boolean;
  handleCancel: () => void;
  handleSend: () => void;
  cancelling: boolean;
  canSend: boolean;
  t: (key: MessageKey) => string;
};

export function ActionBarControls(props: ActionBarControlsProps) {
  const {
    isMobile,
    isMultiLine,
    hasBoundSession,
    canOpenSessionDrawer,
    sessionDrawerOpen,
    detachedBoundSession,
    accentColorRaw,
    accentHex,
    currentSession,
    currentRootId,
    onSessionClick,
    onDraggingChange,
    onNewSession,
    resetForNewSession,
    onSelectProject,
    onSelectSession,
    mode,
    setMode,
    isModeLocked,
    setModeSelectorOpen,
    agent,
    model,
    agentMode,
    effort,
    longContext,
    fastService,
    agents,
    setAgent,
    setModel,
    setAgentMode,
    setEffort,
    setFastService,
    setLongContext,
    setAgents,
    onAgentRestart,
    onExplicitModelSelect,
    onAgentLogin,
    isSelectedAgentUnavailable,
    setAgentSelectorOpen,
    shell,
    shells,
    setShell,
    sending,
    pendingAttachments,
    attachmentInputRef,
    appendPendingAttachments,
    showCancel,
    handleCancel,
    handleSend,
    cancelling,
    canSend,
    t,
  } = props;
  return (
    <div style={{ position: "absolute", right: isMobile ? "4px" : "8px", bottom: isMultiLine ? "6px" : "50%", transform: isMultiLine ? "none" : "translateY(50%)", display: "flex", alignItems: "center", gap: isMobile ? "0px" : "2px", zIndex: 5, transition: "all 0.2s cubic-bezier(0.4, 0, 0, 2, 1)" }}>
      {!currentSession?.projectNodeId && <>
        <SessionRing
          hasBoundSession={hasBoundSession}
          canOpenSessionDrawer={canOpenSessionDrawer}
          sessionDrawerOpen={sessionDrawerOpen}
          detachedBoundSession={detachedBoundSession}
          accentColorRaw={accentColorRaw}
          accentHex={accentHex}
          currentSession={currentSession ?? null}
          currentRootId={currentRootId}
          onSessionClick={onSessionClick ?? (() => {})}
          onDraggingChange={onDraggingChange}
          onNewSession={onNewSession ?? (() => {})}
          onResetForNewSession={resetForNewSession}
          onSelectProject={onSelectProject ?? (() => {})}
          onSelectSession={onSelectSession ?? (() => {})}
        />

        <ModeSelector mode={mode} onModeChange={setMode} compact={true} disabled={isModeLocked} viewportMenu accentColor={accentHex} onOpenChange={setModeSelectorOpen} />
        {mode !== "command" ? (
          <div>
            <AgentSelector
              agent={agent}
              model={model}
              mode={agentMode}
              effort={effort}
              longContext={longContext}
              agents={agents}
              onAgentChange={(nextAgent, nextModel) => {
                const nextStatus = agents.find((item) => item.name === nextAgent);
                const defaults = getAgentDefaults(nextStatus);
                const nextBaseModel = nextModel?.trim() ?? defaults.model;
                const capabilityModel = nextBaseModel || defaults.model;
                const nextModelInfo = nextStatus?.models?.find(
                  (item) => strip1MSuffix(item.id) === strip1MSuffix(capabilityModel),
                );
                const nextAvailableEfforts = nextModelInfo?.efforts ?? nextStatus?.efforts ?? [];
                setAgent(nextAgent);
                setModel(nextBaseModel);
                if (nextAgent !== agent) {
                  setAgentMode("");
                  setFastService(defaults.fastService);
                }
                setEffort(
                  resolveEffortOnSwitch({
                    nextAgent,
                    nextModel: nextBaseModel,
                    prevEffort: effort,
                    defaultEffort: defaults.effort,
                    availableEfforts: nextAvailableEfforts,
                  }),
                );
                // 1M 跟着用户走：下拉传回的是不带后缀的裸 id，不能据此判定"用户关了 1M"。
                setLongContext(
                  resolveLongContextOnSwitch({
                    nextAgent,
                    nextModel: nextBaseModel,
                    prevLongContext: longContext,
                  }),
                );
              }}
              onModeChange={(nextAgentMode) => setAgentMode(nextAgentMode || "")}
              onEffortChange={(nextEffort) => setEffort(nextEffort || "")}
              onLongContextChange={(next) => setLongContext(!!next)}
              fastService={fastService}
              onFastServiceChange={(nextFastService) => setFastService(nextFastService || "")}
              onAgentRestart={onAgentRestart}
              onExplicitModelSelect={onExplicitModelSelect}
              onAgentLogin={onAgentLogin}
              compact={true}
              allowDefaultModel
              warnUnavailable={isSelectedAgentUnavailable}
              defaultExpandOptions
              viewportMenu
              onOpenChange={setAgentSelectorOpen}
            />
          </div>
        ) : (
          <ShellSelector
            shell={shell}
            shells={shells}
            onShellChange={setShell}
            compact={true}
          />
        )}
      </>}
      {currentSession?.projectAgent && (
        <fieldset disabled={sending || currentSession.projectAgent.disabled}
          style={{ padding: 0, margin: 0, border: 0, minWidth: 0 }}>
          <AgentSelector
            agent={currentSession.agent}
            model={currentSession.model}
            agents={currentSession.projectAgent.options}
            onAgentChange={currentSession.projectAgent.select}
            effort={currentSession.effort}
            onEffortChange={currentSession.projectAgent.selectEffort}
            fastService={currentSession.projectAgent.fastService}
            onFastServiceChange={currentSession.projectAgent.selectFastService}
            projectEffort
            queuedSelection={currentSession.projectAgent.queued}
            compact allowDefaultModel defaultExpandOptions viewportMenu
            onOpenChange={setAgentSelectorOpen}
          />
        </fieldset>
      )}
      <>
        <button
          type="button"
          onMouseDown={(event) => event.preventDefault()}
          onClick={() => attachmentInputRef.current?.click()}
          disabled={!currentRootId || sending}
          style={{
            width: "28px",
            height: "28px",
            borderRadius: "8px",
            border: "none",
            background: pendingAttachments.length > 0
              ? appAccentHexToRgba(accentHex, 0.14)
              : "transparent",
            color: pendingAttachments.length > 0
              ? accentColorRaw
              : "var(--text-secondary)",
            display: "flex",
            alignItems: "center",
            justifyContent: "center",
            cursor: !currentRootId || sending ? "not-allowed" : "pointer",
            opacity: !currentRootId || sending ? 0.35 : 1,
          }}
          title={t("action.addAttachment")}
          aria-label={t("action.addAttachment")}
        >
          <PlusIcon />
        </button>
        <button
          data-composer-send
          aria-label={showCancel && currentSession?.projectNodeId ? t("pr.stop") : undefined}
          data-state={showCancel ? "cancel" : "send"}
          type="button"
          onMouseDown={(event) => event.preventDefault()}
          onClick={showCancel ? handleCancel : handleSend}
          disabled={showCancel ? cancelling : !canSend}
          style={{ width: "28px", height: "28px", borderRadius: "8px", border: "none", background: showCancel ? "rgba(239,68,68,0.14)" : (canSend ? accentColorRaw : "transparent"), color: showCancel ? "#ef4444" : (canSend ? "#fff" : "var(--text-secondary)"), display: "flex", alignItems: "center", justifyContent: "center", cursor: showCancel ? (cancelling ? "wait" : "pointer") : (canSend ? "pointer" : "not-allowed"), transition: "all 0.2s", opacity: showCancel ? 1 : (canSend ? 1 : 0.3) }}
        >
          {sending || cancelling ? (
            <SpinnerIcon />
          ) : showCancel ? (
            <CancelIcon />
          ) : (
            <SendIcon />
          )}
        </button>
      </>
      <input
        ref={attachmentInputRef}
        type="file"
        multiple
        style={{ display: "none" }}
        onChange={(event) => {
          const selectedFiles = Array.from(event.target.files || []);
          if (selectedFiles.length > 0) {
            appendPendingAttachments(selectedFiles);
          }
          event.currentTarget.value = "";
        }}
      />
    </div>
  );
}
