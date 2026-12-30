import { watchComposerReceipt, rejectComposerReceipt, type ReceiptCallback } from "./composerReceipts";
import { revertFailedAgent } from "./revertFailedAgent";
/**
 * 普通消息发送编排：准备目标交给 prepareSendMessageTarget，瞬时 slash command 交给专用 hook。
 * 本 hook 保留乐观消息、上下文/插件处理、发送与失败收敛的顺序。
 */

import { useCallback } from "react";
import type { Session } from "../services/session";
import type { SendMessageParams } from "./useSendMessageTypes";
import { prepareSendMessageTarget } from "./prepareSendMessageTarget";import { useSendMessageSlashCommand } from "./useSendMessageSlashCommand";
import type { Exchange, SessionItem, SessionMode } from "../app/appSession";
import { useI18n } from "../i18n";
import { buildClientContext } from "../services/prefs/context";
import { sessionService } from "../services/session";
import { reportError } from "../services/net/error";
import { withPlanPrefix } from "../shared/planCommand";
import {
  buildMessageWithViewContext,
  hasExplicitFileContext,
  toPluginInput,
} from "../app/appMisc";
import {
  isSessionShownInMain,
  shouldAutoSelectNewSession,
  toSessionItem,
} from "../app/appSession";
import { mergeSessionItems } from "../services/session/sessionListMerge";
import { getViewModeSystemPrompt } from "../renderer/viewCatalog";
import { writePatchMultiProjectSession } from "./appSessionWrites";

export type { SendMessageParams } from "./useSendMessageTypes";

export function useSendMessage(params: SendMessageParams): {
  handleSendMessage: (
    message: string,
    mode: SessionMode,
    agent: string,
    model?: string,
    agentMode?: string,
    effort?: string,
    fastService?: "" | "on" | "off",
    shell?: string,
    newSessionWorktree?: {
      create: boolean;
      branchMode: "new" | "existing";
      branch: string;
    },
    onAccepted?: ReceiptCallback,
  ) => Promise<void>;
} {
  const { t } = useI18n();
  const runSlashCommand = useSendMessageSlashCommand(params);
  const {
    boundSessionByRootRef,
    currentRootIdRef,
    currentSessionRef,
    getNodeIdForRoot,
    drawerSessionByRootRef,
    fileRef,
    interactionModeRef,
    mainViewRef,
    managedRootByIdRef,
    pendingDraftRef,
    pendingRequestRef,
    pluginBypassRef,
    pluginManagerRef,
    pluginQueryRef,
    selectedSessionByRootRef,
    selectedSessionRef,
    sessionCacheRef,
    sessionWrites,
    setSlashCommandResults,
    setMultiProjectSessionGroups,
    setInteractionMode,
    setPendingPlanMode,
    setSelectedSession,
    attachedFileContext,
    pendingPlanMode,
    slashCommandResults,
    setBoundSessionForRoot,
    setDrawerSessionForRoot,
    setMultiProjectSessionPending,
    setDrawerOpenForRoot,
    bumpCacheVersion,
    clearLocalPendingForSession,
    resolvePendingForSession,
    clearSlashCommandResultForSession,
    rootSessionKey,
    scopedRootKey,
    updateSessionAgentForKey,
  } = params;

  const handleSendMessage = useCallback(
    async (
      message: string,
      mode: SessionMode,
      agent: string,
      model?: string,
      agentMode?: string,
      effort?: string,
      fastService?: "" | "on" | "off",
      shell?: string,
      newSessionWorktree?: {
        create: boolean;
        branchMode: "new" | "existing";
        branch: string;
      },
      onAccepted?: ReceiptCallback,
    ) => {
      const target = prepareSendMessageTarget(params, {
        message, mode, agent, model, agentMode, effort, fastService, shell,
        newSessionName: t("session.new"),
      });
      if (!target) throw new Error(t("session.messageSendFailedNotReady"));
      if ("blocked" in target) {
        // 草稿还没拿到服务端会话 ID：既不能续接也不能当成「没有会话」（那样会再开一条）。
        // 明确告诉用户去哪儿把这条会话找回来，而不是让消息静静消失。
        console.warn("[session/send] blocked", target);
        reportError("network.disconnected", t("session.draftKeyMissing"), {
          details: { rootId: target.rootId },
        });
        throw new Error(t("session.draftKeyMissing"));
      }
      const {
        activeRoot, sendSessionKey, effectiveMode, effectiveAgent,
        effectiveModel, effectiveAgentMode, effectiveEffort, effectiveFastService,
        effectiveShell, transientSlashCommand, isQueueSend,
      } = target;
      let session = target.session;
      if (transientSlashCommand) {
        await runSlashCommand({
          activeRoot, sendSessionKey, session, effectiveAgent, effectiveModel,
          effectiveAgentMode, effectiveEffort, effectiveFastService, transientSlashCommand,
        });
        onAccepted?.(sendSessionKey || "", "", true);
        return;
      }
      if (sendSessionKey) {
        clearSlashCommandResultForSession(activeRoot, sendSessionKey);
      }
      const runningTransientLoginKeys = Array.from(
        new Set(
          Object.values(slashCommandResults)
            .filter(
              (value) =>
                value.rootId === activeRoot &&
                value.command === "login" &&
                value.status === "running",
            )
            .map((value) => value.sessionKey),
        ),
      );
      if (runningTransientLoginKeys.length > 0) {
        await Promise.all(
          runningTransientLoginKeys.map((sessionKey) =>
            sessionService.cancelMessage(activeRoot, sessionKey),
          ),
        );
      }
      setSlashCommandResults((prev) => {
        let changed = false;
        const next = { ...prev };
        for (const [key, value] of Object.entries(prev)) {
          if (value.rootId === activeRoot && value.sessionKey.startsWith("transient-")) {
            delete next[key];
            changed = true;
          }
        }
        return changed ? next : prev;
      });
      const now = new Date().toISOString();
      const requestId = sessionService.createRequestId("msg");
      const tempKey = sendSessionKey ? "" : session?.key || "";
      if (onAccepted) watchComposerReceipt(requestId, onAccepted, tempKey);
      const userEx: Exchange = {
        role: "user",
        agent: effectiveAgent,
        model: effectiveModel,
        mode: effectiveAgentMode,
        effort: effectiveEffort,
        fast_service: effectiveFastService,
        content: message,
        timestamp: now,
        request_id: requestId,
        pending_ack: true,
      };
      if (sendSessionKey) {
        const targetSessionKey = sendSessionKey;
        setMultiProjectSessionPending(activeRoot, targetSessionKey, true);
        if (!isQueueSend) {
          const patchAgent = (item: SessionItem) => ({
            ...(item as any),
            updated_at: now,
            agent: effectiveAgent,
            model: effectiveModel,
            mode: effectiveAgentMode,
            effort: effectiveEffort,
            fast_service: effectiveFastService,
            shell: effectiveShell,
          } as SessionItem);
          const nodeId = getNodeIdForRoot(activeRoot) || "";
          sessionWrites.patchItems(
            (item) =>
              (item.key || item.session_key) === targetSessionKey &&
              (!item.root_id || item.root_id === activeRoot) &&
              (!nodeId || !item._nodeId || item._nodeId === nodeId),
            patchAgent,
          );
          setMultiProjectSessionGroups((prev) =>
            writePatchMultiProjectSession(prev, activeRoot, targetSessionKey, nodeId, patchAgent),
          );
        }
      }
      pendingRequestRef.current[requestId] = {
        rootId: activeRoot,
        mode: effectiveMode,
        agent: effectiveAgent,
        model: effectiveModel,
        agentMode: effectiveAgentMode,
        effort: effectiveEffort,
        fastService: effectiveFastService,
        shell: effectiveShell,
        message,
        timestamp: now,
        requestId,
        sessionKey: sendSessionKey || undefined,
        previousAgentConfig: target.previousAgentConfig,
        tempKey,
      };
      if (sendSessionKey && !isQueueSend) {
        const ck = rootSessionKey(activeRoot, sendSessionKey);
        const cached =
          sessionCacheRef.current[ck] || ({ ...(session as any) } as Session);
        const prevExchanges = Array.isArray((cached as any).exchanges)
          ? ((cached as any).exchanges as Exchange[])
          : [];
        sessionCacheRef.current[ck] = {
          ...(cached as any),
          exchanges: [...prevExchanges, userEx],
          agent: effectiveAgent,
          model: effectiveModel,
          mode: effectiveAgentMode,
          effort: effectiveEffort,
          fast_service: effectiveFastService,
          shell: effectiveShell,
          updated_at: now,
        } as Session;
        session = sessionCacheRef.current[ck];
        bumpCacheVersion();
      } else if (!sendSessionKey) {
        const tempSessionKey = session?.key || "";
        pendingDraftRef.current = {
          rootId: activeRoot,
          mode: effectiveMode,
          agent: effectiveAgent,
          model: effectiveModel,
          agentMode: effectiveAgentMode,
          effort: effectiveEffort,
          fastService: effectiveFastService,
          shell: effectiveShell,
          message,
          timestamp: now,
          requestId,
          tempKey,
        };
        const draftSession = {
          ...(session as any),
          exchanges: [userEx],
          updated_at: now,
        } as Session;
        if (tempSessionKey) {
          setMultiProjectSessionPending(activeRoot, tempSessionKey, true);
          sessionCacheRef.current[rootSessionKey(activeRoot, tempSessionKey)] =
            draftSession;
          const draftItem = toSessionItem(activeRoot, {
            ...(draftSession as any),
            key: tempSessionKey,
            session_key: tempSessionKey,
            root_id: activeRoot,
            _nodeId: getNodeIdForRoot(activeRoot),
            created_at: now,
            updated_at: now,
          });
          if (draftItem) {
            sessionWrites.mergeIncoming([draftItem]);
            // 新建会话立即同步进右侧多项目列表，避免依赖 WS 重拉（断连/竞态时永不出现）
            setMultiProjectSessionGroups((prev) => {
              const draftNodeId = getNodeIdForRoot(activeRoot) || "";
              const existing = prev.find((g) => g.rootId === activeRoot && String(g._nodeId || "") === draftNodeId);
              if (existing) {
                return prev.map((g) =>
                  g.rootId === activeRoot && String(g._nodeId || "") === draftNodeId
                    ? { ...g, sessions: mergeSessionItems(g.sessions, [draftItem]) }
                    : g,
                );
              }
              const rootName =
                (managedRootByIdRef.current as Record<string, any>)[activeRoot]?.display_name ||
                activeRoot;
              return [
                {
                  rootId: activeRoot,
                  _nodeId: draftNodeId || undefined,
                  rootName,
                  latestSessionTime: draftItem.updated_at || now,
                  sessions: [draftItem],
                  totalCount: 1,
                },
                ...prev,
              ];
            });
          }
          bumpCacheVersion();
          // 判据见 appSession.shouldAutoSelectNewSession。
          if (
            shouldAutoSelectNewSession({
              selectedSession: selectedSessionRef.current,
              mainView: mainViewRef.current,
              interactionMode: interactionModeRef.current,
              draftItem,
            })
          ) {
            selectedSessionByRootRef.current[scopedRootKey(activeRoot)] =
              tempSessionKey;
            selectedSessionRef.current = draftItem;
            setSelectedSession(draftItem);
            interactionModeRef.current = "main";
            setInteractionMode("main");
            setDrawerOpenForRoot(activeRoot, false);
          }
        }
        session = draftSession;
      }
      const isBoundInMain = isSessionShownInMain({
        selectedKey: selectedSessionRef.current?.key || "",
        sendSessionKey,
        tempKey: tempKey || "",
        interactionMode: interactionModeRef.current,
      });
      if (!isBoundInMain) {
        setInteractionMode("drawer");
        setDrawerOpenForRoot(activeRoot, true);
      }
      if (!isQueueSend) {
        // pending 不再写在会话对象上（唯一真相是 multiProjectPendingByKey）。
        setDrawerSessionForRoot(activeRoot, session as Session);
      }
      const explicitFileContext = hasExplicitFileContext(message);
      const selection =
        explicitFileContext || !attachedFileContext?.filePath
          ? undefined
          : {
              filePath: attachedFileContext.filePath,
              startLine: attachedFileContext.startLine,
              endLine: attachedFileContext.endLine,
              text: attachedFileContext.text,
            };
      const context = buildClientContext({
        currentRoot: activeRoot,
        selection,
        pluginCatalog:
          effectiveMode === "plugin" ? await getViewModeSystemPrompt() : undefined,
      });
      // 断线自愈要按原样重放这条请求（同 requestId、同上下文），见 pendingDraftRecovery。
      if (pendingRequestRef.current[requestId]) {
        pendingRequestRef.current[requestId].context = context;
      }
      let outgoingMessage = message;
      const applyPendingPlanPrefix = pendingPlanMode && !sendSessionKey;
      const currentFile = fileRef.current;
      if (currentFile && !pluginBypassRef.current) {
        try {
          const pluginInput = toPluginInput(currentFile, pluginQueryRef.current);
          // 插件表按项目身份 (node, root) 分桶：同名项目不能拿到另一台机器的插件
          const plugin = pluginManagerRef.current.match(activeRoot, pluginInput, getNodeIdForRoot(activeRoot));
          if (plugin?.viewContext) {
            outgoingMessage = buildMessageWithViewContext(
              message,
              pluginManagerRef.current.viewContext(plugin, pluginInput),
            );
          }
        } catch (err) {
          console.warn("[plugin/view-context] failed", err);
        }
      }
      if (applyPendingPlanPrefix) {
        outgoingMessage = withPlanPrefix(outgoingMessage);
      }
      const sent = await sessionService.sendMessage(
        activeRoot,
        sendSessionKey || undefined,
        outgoingMessage,
        effectiveMode,
        effectiveAgent,
        effectiveModel || undefined,
        effectiveAgentMode || undefined,
        effectiveEffort || undefined,
        effectiveFastService,
        context,
        effectiveShell || undefined,
        requestId,
        newSessionWorktree,
      );
      if (sent && applyPendingPlanPrefix) {
        setPendingPlanMode(false);
      }
      console.info("[session/send] dispatched", { requestId, rootId: activeRoot, sessionKey: sendSessionKey || null, tempKey: tempKey || null, sent });
      if (!sent) {
        rejectComposerReceipt(requestId);
        console.warn("[session/send] dispatch_failed", { requestId, rootId: activeRoot, sessionKey: sendSessionKey || null });
        reportError("network.disconnected", t("session.messageSendFailedNotReady"), {
          details: {
            requestId,
            rootId: activeRoot,
            sessionKey: sendSessionKey || null,
          },
        });
        const failed = pendingRequestRef.current[requestId];
        delete pendingRequestRef.current[requestId];
        if (failed && sendSessionKey && revertFailedAgent(params, failed)) {
          clearLocalPendingForSession(activeRoot, sendSessionKey);
          bumpCacheVersion();
        }
      }
      if (!sent && !sendSessionKey && tempKey) {
        setMultiProjectSessionPending(activeRoot, tempKey, false);
        sessionWrites.removeItems((item) => (item.key || item.session_key) === tempKey);
        delete sessionCacheRef.current[rootSessionKey(activeRoot, tempKey)];
        if (boundSessionByRootRef.current[scopedRootKey(activeRoot)] === tempKey) {
          setBoundSessionForRoot(activeRoot, null);
        }
      }
      if (!sent) throw new Error(t("session.messageSendFailedNotReady"));
    },
    [
      attachedFileContext,
      getNodeIdForRoot,
      sessionWrites,
      setMultiProjectSessionGroups,
      rootSessionKey,
      mergeSessionItems,
      bumpCacheVersion,
      clearSlashCommandResultForSession,
      runSlashCommand,
      slashCommandResults,
      setBoundSessionForRoot,
      setDrawerOpenForRoot,
      setDrawerSessionForRoot,
      setMultiProjectSessionPending,
      updateSessionAgentForKey,
      pendingPlanMode,
    ],
  );

  return { handleSendMessage };
}
