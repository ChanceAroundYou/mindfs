import { useCallback, useEffect, useRef, useState } from "react";
import { fetchAgents, fetchShells, restartAgent, type AgentStatus } from "../../services/agents";
import { getRootNodeId } from "../../services/net/rootNode";
import { useAgentModelPreference } from "./useAgentModelPreference";
import type { UploadProgress } from "../../services/upload";
import type { TokenEditorHandle } from "../../shared/actionBarTypes";
import { useI18n, type MessageKey } from "../../i18n/index";
import {
  appAccentHexToRgba,
  chatBlurPlaceholderKeys,
  IME_ENTER_GUARD_MS,
  modePlaceholderKeys,
  wsStatusMeta,
} from "../../shared/actionBarUtils";
import { useAppearanceSync } from "./useAppearanceSync";
import { useResponsive } from "../../hooks/useResponsive";
import { DEFAULT_NODE_COLOR } from "../../services/net/nodeRegistry";
import { useCandidates } from "./useCandidates";
import { useDisplayStatus } from "./useDisplayStatus";
import { useInputHistory } from "./useInputHistory";
import { composerEditorInsets, useComposerEditorHeight } from "./useComposerEditorHeight";
import { usePendingAttachments } from "./usePendingAttachments";
import { useWorktreeState } from "./useWorktreeState";
import {
  getAgentDefaults,
  has1MSuffix,
  isClaudeAgentName,
  modelBaseForAgent,
  with1MSuffix,
} from "./modelUtils";
import { type ActionBarProps } from "./actionTypes";
import type { ShellStatus } from "../../services/agents";
import type { SessionMode } from "../../shared/actionBarTypes";
import { useActionBarHandlers } from "./useActionBarHandlers";
import { composerDraftKey, readComposerDraft, subscribeComposerDraft, writeComposerDraft } from "./composerDraft";

export function useActionBar(props: ActionBarProps) {
  const {
    status = "disconnected",
    agentsVersion = 0,
    codexRateLimitsRefreshToken = 0,
    currentRootId,
    currentRootNodeId,
    currentRootIsGitRepo = false,
    currentSession,
    pendingPlanMode = false,
    rootColor = null,
    hideComposer = false,
    editDraftRequest = null,
    inputHistory = [],
    onSendMessage,
    onSetPlanMode,
    onCancelCurrentTurn,
    onRequestFileContext,
    mobileEnterKeySends = false,
    sendShortcut = null,
  } = props;

  const { t } = useI18n();
  const [mode, setMode] = useState<SessionMode>("chat");
  const [agent, setAgent] = useState("");
  const [model, setModel] = useState("");
  const [agentMode, setAgentMode] = useState("");
  const [effort, setEffort] = useState("");
  const [fastService, setFastService] = useState<"" | "on" | "off">("");
  const [longContext, setLongContext] = useState(false);
  const [agents, setAgents] = useState<AgentStatus[]>([]);
  const [shells, setShells] = useState<ShellStatus[]>([]);
  const [shell, setShell] = useState("");
  const draftKey = composerDraftKey(currentSession?.projectNodeId ? "router" : "session", currentSession?.projectNodeId || currentRootNodeId || getRootNodeId(currentRootId || "") || "", currentRootId || "", currentSession?.key || currentSession?.session_key || "new");
  const currentDraftKeyRef = useRef(draftKey);
  currentDraftKeyRef.current = draftKey;
  const [serializedInput, setSerializedInputState] = useState(() => readComposerDraft(draftKey));
  const serializedInputRef = useRef(serializedInput);
  const setSerializedInput: typeof setSerializedInputState = useCallback((value) => {
    const next = typeof value === "function" ? value(serializedInputRef.current) : value;
    serializedInputRef.current = next;
    writeComposerDraft(draftKey, next);
    setSerializedInputState(next);
  }, [draftKey]);
  const [activeToken, setActiveToken] = useState<{ type: "file" | "slash" | "prompt" | "command"; query: string } | null>(null);
  const [sending, setSending] = useState(false);
  const [uploadProgress, setUploadProgress] = useState<UploadProgress | null>(null);
  const [cancelling, setCancelling] = useState(false);
  const [isFocused, setIsFocused] = useState(false);
  const [blurPlaceholderKey, setBlurPlaceholderKey] = useState<MessageKey>(
    () => chatBlurPlaceholderKeys[Math.floor(Math.random() * chatBlurPlaceholderKeys.length)] || "action.placeholder.chat",
  );
  const [agentSelectorOpen, setAgentSelectorOpen] = useState(false);
  const [modeSelectorOpen, setModeSelectorOpen] = useState(false);
  const syncedSessionSignatureRef = useRef<string>("");
  const editorRef = useRef<TokenEditorHandle>(null);
  useEffect(() => {
    const restore = () => {
      const text = readComposerDraft(draftKey);
      serializedInputRef.current = text;
      setSerializedInputState(text);
      editorRef.current?.setText(text);
    };
    restore();
    return subscribeComposerDraft(key => {
      if (key === draftKey && readComposerDraft(key) !== serializedInputRef.current) restore();
    });
  }, [draftKey, hideComposer]);
  const suppressedCommandCandidateTextRef = useRef("");
  const attachmentInputRef = useRef<HTMLInputElement>(null);
  const uploadAbortRef = useRef<AbortController | null>(null);
  const isComposingRef = useRef(false);
  const compositionGuardUntilRef = useRef(0);
  const { isMobile } = useResponsive();
  const isDark = useAppearanceSync();
  const clearActiveToken = useCallback(() => setActiveToken(null), []);
  const {
    candidates,
    setCandidates,
    activeCandidateIndex,
    setActiveCandidateIndex,
    candidateItemRefs,
    bumpPromptCandidateRefresh,
  } = useCandidates({ projectNodeId: currentSession?.projectNodeId, activeToken, currentRootId, agent, mode, isFocused, clearActiveToken });
  const clearCandidates = useCallback(() => {
    setCandidates([]);
    setActiveCandidateIndex(0);
  }, []);
  const {
    pendingAttachments,
    appendPendingAttachments,
    removePendingAttachment,
    clearPendingAttachments,
  } = usePendingAttachments(draftKey);
  const {
    createWorktree,
    setCreateWorktree,
    worktreeBranchMode,
    setWorktreeBranchMode,
    worktreeBranch,
    setWorktreeBranch,
    worktreeBranches,
    worktreeBranchesLoading,
    worktreeBranchError,
  } = useWorktreeState({ currentRootId, currentRootNodeId, currentRootIsGitRepo, currentSession, mode });
  const [ringDragging, setRingDragging] = useState(false);
  const isConnected = status === "connected";
  const displayStatus = useDisplayStatus(status);
  const connectionMeta = wsStatusMeta(displayStatus, t);
  const accentColorRaw = String(rootColor || "").trim() || "var(--accent-color)";
  const accentHex = String(rootColor || "").trim() || DEFAULT_NODE_COLOR;

  useEffect(() => {
    const sessionKey = currentSession?.key || currentSession?.session_key || null;
    if (!currentSession) {
      syncedSessionSignatureRef.current = "";
      return;
    }
    const nextMode = currentSession.type === "plugin" ? "plugin" : currentSession.type === "command" ? "command" : "chat";
    const nextAgent = currentSession.agent || "";
    const nextModel = currentSession.model || "";
    const nextShell = currentSession.shell || "";
    const nextAgentMode = currentSession.mode || "";
    const nextEffort = currentSession.effort || "";
    const nextFastService = (currentSession.fast_service || "") as "" | "on" | "off";
    const nextLongContext = isClaudeAgentName(currentSession.agent) && has1MSuffix(currentSession.model || "");
    const signature = `${sessionKey || ""}::${nextMode}::${nextAgent}::${nextModel}::${nextShell}::${nextAgentMode}::${nextEffort}::${nextFastService}::${nextLongContext ? "1m" : ""}`;
    if (syncedSessionSignatureRef.current === signature) {
      return;
    }
    syncedSessionSignatureRef.current = signature;
    setMode(nextMode);
    setAgent(nextAgent);
    setModel(nextModel);
    setShell(nextShell);
    setAgentMode(nextAgentMode);
    setEffort(nextEffort);
    setFastService(nextFastService);
    setLongContext(nextLongContext);
  }, [currentSession]);

  useEffect(() => {
    if (!currentSession?.pending) {
      setCancelling(false);
    }
  }, [currentSession?.key, currentSession?.session_key, currentSession?.pending]);

  const agentNodeId = getRootNodeId(currentRootId || "", currentRootNodeId || undefined);
  useEffect(() => {
    if (currentSession?.projectNodeId) return;
    let active = true;
    Promise.all([fetchAgents(true, agentNodeId), fetchShells(true, agentNodeId)])
      .then(([nextAgents, nextShells]) => {
        if (!active) return;
        setAgents(nextAgents);
        setShells(nextShells);
      })
      .catch((err) => console.error("Failed to fetch agents:", err));
    return () => { active = false; };
  }, [agentsVersion, agentNodeId, currentRootId, currentSession?.projectNodeId]);

  useEffect(() => {
    if (mode !== "command" || shells.length === 0) {
      return;
    }
    if (shells.some((item) => item.id === shell || item.command === shell || item.resolved_command === shell)) {
      return;
    }
    const preferred = shells.find((item) => item.default) || shells[0];
    setShell(preferred?.id || "");
  }, [mode, shell, shells]);

  useEffect(() => {
    if (currentSession || agents.length === 0) return;
    if (agents.some((a) => a.name === agent)) return;
    const preferred = agents.find((a) => a.available) ?? agents[0];
    if (!preferred) {
      return;
    }
    const defaults = getAgentDefaults(preferred);
    setAgent(preferred.name);
    setModel(defaults.model);
    setAgentMode("");
    setEffort(defaults.effort);
    setFastService(defaults.fastService);
  }, [agent, agents, currentSession]);

  useEffect(() => {
    if (!agent || !model) {
      return;
    }
    const selectedAgent = agents.find((item) => item.name === agent);
    if (!selectedAgent) {
      return;
    }
    const hasModel = (selectedAgent.models ?? []).some(
      (item) => modelBaseForAgent(selectedAgent.name, item.id) === modelBaseForAgent(selectedAgent.name, model),
    );
    if (!hasModel) {
      setModel("");
      if (isClaudeAgentName(selectedAgent.name) && longContext) {
        setLongContext(false);
      }
    }
  }, [agent, longContext, model, agents]);

  const selectedAgent = agents.find((item) => item.name === agent);
  const selectedModelInfo =
    (selectedAgent?.models ?? []).find(
      (item) => modelBaseForAgent(selectedAgent?.name, item.id) === modelBaseForAgent(selectedAgent?.name, model),
    )
    || (selectedAgent?.models ?? []).find(
      (item) => modelBaseForAgent(selectedAgent?.name, item.id) === modelBaseForAgent(selectedAgent?.name, selectedAgent?.default_model_id || selectedAgent?.current_model_id || ""),
    );
  const availableEfforts = selectedModelInfo?.efforts ?? selectedAgent?.efforts ?? [];
  const isCodexEffortAgent = selectedAgent?.name === "codex";
  const supportsEffort =
    availableEfforts.length > 0 && !!selectedModelInfo?.supportEffort;
  const supportsServiceTier = !!selectedAgent?.supports_fast_service;
  const supportsLongContext = isClaudeAgentName(agent);
  const { handleExplicitModelSelect, pending } = useAgentModelPreference(
    agentNodeId, draftKey, agent, model, setModel, setAgents,
  );
  // 回执记录实际运行的型号。配置默认命中时仍在菜单选中默认项，用户固定的同名型号则保留。
  const defaultId = getAgentDefaults(selectedAgent).model;
  const followsConfig = !pending && selectedAgent?.default_model_source === "config"
    && modelBaseForAgent(agent, model) === modelBaseForAgent(agent, defaultId);
  const selectedModel = followsConfig ? "" : model;
  const effectiveModelForSend = supportsLongContext
    ? with1MSuffix(selectedModel || (longContext ? defaultId : ""), longContext) : selectedModel;
  const pendingReset = !selectedModel && pending?.model === "" && !currentSession?.projectNodeId
    ? pending.saved : undefined;
  const planModeActive = (!!currentSession?.plan_mode || pendingPlanMode) && mode !== "command";
  const planSessionKey = currentSession?.key || currentSession?.session_key || "";
  const planRootId = currentSession?.root_id || currentRootId || "";
  const sessionHistoryKey = currentSession?.key || currentSession?.session_key || "";

  useEffect(() => {
    // 目录尚在加载，不能据此清掉会话回填的档位。
    if (!selectedAgent) return;
    if (!supportsEffort) {
      if (effort) {
        setEffort("");
      }
      return;
    }
    if (effort && !availableEfforts.includes(effort)) {
      setEffort(getAgentDefaults(selectedAgent).effort);
    }
  }, [supportsEffort, effort, availableEfforts, selectedAgent, isCodexEffortAgent]);

  useEffect(() => {
    if (!supportsServiceTier) {
      return;
    }
    if (fastService === "on" && !selectedAgent?.supports_fast_service) {
      setFastService(getAgentDefaults(selectedAgent).fastService);
    }
  }, [supportsServiceTier, fastService, selectedAgent]);

  useEffect(() => {
    if (!supportsLongContext && longContext) {
      setLongContext(false);
    }
  }, [supportsLongContext, longContext]);

  const {
    isMultiLine,
    syncEditorHeight,
    resetEditorHeight,
  } = useComposerEditorHeight(editorRef);

  const {
    inputHistoryIndex,
    setInputHistoryIndex,
    applyingInputHistoryRef,
    inputHistoryDraftRef,
    navigateInputHistory,
    resetHistoryCursor,
  } = useInputHistory({
    editorRef,
    serializedInput,
    inputHistory,
    sessionHistoryKey,
    syncEditorHeight,
    clearActiveToken,
    clearCandidates,
    setSerializedInput,
  });

  useEffect(() => {
    if (!editDraftRequest) {
      return;
    }
    const nextText = editDraftRequest.content || "";
    editorRef.current?.setText(nextText);
    setSerializedInput(nextText);
    suppressedCommandCandidateTextRef.current = "";
    setActiveToken(null);
    setCandidates([]);
    setActiveCandidateIndex(0);
    requestAnimationFrame(syncEditorHeight);
  }, [editDraftRequest, syncEditorHeight]);

  const {
    handleEditorChange,
    applyCandidate,
    removePromptLocally,
    handleSend,
    handleCancel,
    isCompositionActive,
    handleKeyDown,
    handleEditorEnter,
    handleEditorPaste,
    resetForNewSession,
  } = useActionBarHandlers({
    mode, agent, setAgent, setModel, setAgentMode, setEffort, setFastService, setLongContext, agents,
    currentRootId, currentRootIsGitRepo, currentSession, mobileEnterKeySends, sendShortcut,
    onSendMessage, onSetPlanMode, onCancelCurrentTurn,
    serializedInput, setSerializedInput, activeToken, setActiveToken, inputHistoryIndex,
    setInputHistoryIndex, applyingInputHistoryRef, inputHistoryDraftRef, editorRef,
    suppressedCommandCandidateTextRef, isComposingRef, compositionGuardUntilRef,
    candidates: { candidates, setCandidates, activeCandidateIndex, setActiveCandidateIndex, bumpPromptCandidateRefresh },
    pendingAttachments, clearPendingAttachments, removePendingAttachment, appendPendingAttachments,
    draftKey, currentDraftKeyRef,
    sending, setSending, cancelling, setCancelling, uploadAbortRef, setUploadProgress,
    isMobile, isConnected, effectiveModelForSend, pendingReset, longContext, agentMode, supportsEffort, effort,
    supportsServiceTier, fastService, shell, planSessionKey, planRootId,
    createWorktree, worktreeBranchMode, worktreeBranch, setCreateWorktree,
    setWorktreeBranchMode, setWorktreeBranch, resetEditorHeight, syncEditorHeight,
    navigateInputHistory, syncedSessionSignatureRef, t,
  });

  const isSelectedAgentUnavailable = agents.length > 0 ? agents.find((a) => a.name === agent)?.available === false : false;
  const canSend = (!!serializedInput.trim() || pendingAttachments.length > 0) && isConnected && !sending && (mode === "command" || !!agent);
  const hasBoundSession = !!currentSession;
  const hasDraft = !!serializedInput.trim() || pendingAttachments.length > 0;
  const showCancel = !!currentSession?.pending && !!currentSession?.key && !hasDraft;
  const isModeLocked = !!currentSession;

  useEffect(() => {
    if (isMobile || !showCancel) {
      return;
    }
    const cancelOnEscape = (event: KeyboardEvent) => {
      if (event.defaultPrevented || event.key !== "Escape" || isCompositionActive(event) || event.repeat) {
        return;
      }
      event.preventDefault();
      void handleCancel();
    };
    window.addEventListener("keydown", cancelOnEscape);
    return () => window.removeEventListener("keydown", cancelOnEscape);
  }, [handleCancel, isCompositionActive, isMobile, showCancel]);

  const inputPlaceholder = currentSession?.projectNodeId ? t("pr.placeholder") : currentSession && !currentSession.pending
    ? t("action.placeholder.newSessionSwipe")
    : mode === "chat" && !isFocused
      ? t(blurPlaceholderKey)
      : t(modePlaceholderKeys[mode]);
  const editorInsets = composerEditorInsets(
    isMultiLine,
    currentSession?.projectNodeId ? 108 : mode === "command" ? (isMobile ? 92 : 116) : isMobile ? 124 : 148,
  );
  const editorMinHeight = 44;
  const handleAgentRestart = useCallback(async (targetAgent: string) => {
    await restartAgent(targetAgent, agentNodeId);
    setAgents(await fetchAgents(true, agentNodeId));
  }, [agentNodeId]);

  return {
    mode, setMode,
    agent, setAgent,
    model: selectedModel, setModel,
    agentMode, setAgentMode,
    effort, setEffort,
    fastService, setFastService,
    longContext, setLongContext,
    agents, setAgents,
    handleAgentRestart,
    handleExplicitModelSelect,
    shells, setShells,
    shell, setShell,
    serializedInput, setSerializedInput,
    activeToken, setActiveToken,
    sending, setSending,
    uploadProgress, setUploadProgress,
    cancelling, setCancelling,
    isFocused, setIsFocused,
    blurPlaceholderKey, setBlurPlaceholderKey,
    agentSelectorOpen, setAgentSelectorOpen,
    modeSelectorOpen, setModeSelectorOpen,
    ringDragging, setRingDragging,
    isConnected,
    candidates, setCandidates,
    activeCandidateIndex, setActiveCandidateIndex,
    candidateItemRefs,
    bumpPromptCandidateRefresh,
    clearCandidates,
    pendingAttachments,
    appendPendingAttachments,
    removePendingAttachment,
    clearPendingAttachments,
    createWorktree, setCreateWorktree,
    worktreeBranchMode, setWorktreeBranchMode,
    worktreeBranch, setWorktreeBranch,
    worktreeBranches, worktreeBranchesLoading, worktreeBranchError,
    isMobile,
    isDark,
    clearActiveToken,
    editorRef,
    suppressedCommandCandidateTextRef,
    attachmentInputRef,
    uploadAbortRef,
    isComposingRef,
    compositionGuardUntilRef,
    selectedAgent,
    selectedModelInfo,
    availableEfforts,
    isCodexEffortAgent,
    supportsEffort,
    supportsServiceTier,
    supportsLongContext,
    effectiveModelForSend,
    planModeActive,
    planSessionKey,
    planRootId,
    sessionHistoryKey,
    isMultiLine,
    syncEditorHeight,
    resetEditorHeight,
    inputHistoryIndex,
    setInputHistoryIndex,
    applyingInputHistoryRef,
    inputHistoryDraftRef,
    navigateInputHistory,
    resetHistoryCursor,
    handleEditorChange,
    applyCandidate,
    removePromptLocally,
    handleSend,
    handleCancel,
    isCompositionActive,
    handleKeyDown,
    handleEditorEnter,
    handleEditorPaste,
    resetForNewSession,
    isSelectedAgentUnavailable,
    canSend,
    hasBoundSession,
    hasDraft,
    showCancel,
    isModeLocked,
    inputPlaceholder,
    editorInsets,
    editorMinHeight,
    hideComposer,
    connectionMeta,
    accentColorRaw,
    accentHex,
    displayStatus,
  };
}
