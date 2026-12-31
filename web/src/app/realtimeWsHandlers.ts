import type { SessionServiceEvent } from "../shared/sessionTypes";
import { updateSteerPreviews } from "../services/session/sessionSteerOverlay";
import { rejectComposerReceipt } from "./composerReceipts";
import { noteSessionCompletion } from "../shared/streamActivity";
import { createSteerResultHandler } from "./realtimeWsSteerResult";
import { scopeSessionKey } from "../shared/scope";
import { alertDialog } from "../services/dialog";
import { translateNow } from "../i18n";
import { revertFailedAgent } from "./revertFailedAgent";
import type { GitHubImportState } from "../shared/projectAddTypes";
import type { UpdateState } from "../services/update";
import { unreadCompletedAdd, unreadKey } from "../shared/unreadCompleted";
import type { Exchange, SessionQueueItem } from "./appSession";
import { dropTransientExchanges, isSamePendingEcho, sessionService, type Session } from "../services/session";
import { reportError } from "../services/net/error";
import { applyNodesFromServer, syncNodesFromServer } from "../services/net/nodeRegistry";
import { normalizeUpdateState } from "./appMisc";
import type { RealtimeEventsContext } from "./useRealtimeEventsContext";
import { createSessionMetaHandlers } from "./realtimeWsSessionMeta";
import { handleSessionUserMessage } from "./realtimeWsUserMessage";
import { handleSessionAccepted } from "./realtimeWsSessionAccepted";
import { handleRootChanged } from "./realtimeWsRootChanged";
import { createRealtimeWsTaskHandlers } from "./realtimeWsTaskHandlers";
import { recoverOrphanedDrafts } from "./pendingDraftRecovery";
import { applyTurnCompletion } from "./applyTurnCompletion";
import { learnNodeIdentitiesOnce } from "./nodeIdentitySync";
import { discardPendingSessionChunks } from "./realtimeWsSessionStream";
function realtimeEventNode(payload: any): string | undefined {
  const node = payload?._nodeId || payload?.nodeId;
  return typeof node === "string" ? node.trim() || undefined : undefined;
}
export type RealtimeWsHandlersLocal = {
  reloadSessionForReplay: (rootID: string, sessionKey: string) => Promise<void>;
  getReplayTargetsForRoot: (rootID: string) => string[];
  replayTargetsForAllRoots: (onlyRootID?: string | null, reconnect?: SessionServiceEvent) => void;
  refreshSessionRelatedFiles: (rootID: string, sessionKey: string) => void;
  handleSessionStreamDone: (rootID: string, sessionKey: string) => boolean;
  handleSessionStream: (payload: any) => void;
  handleSlashCommandStream: (payload: any) => void;
  handleSlashCommandDone: (payload: any) => void;
  handleFileChanged: (payload: any) => void;
  handleFileChangedBatch: (payload: any) => void;
};
export function createRealtimeWsHandlers(
  ctx: RealtimeEventsContext,
  local: RealtimeWsHandlersLocal,
): Record<string, (event: any, payload: any) => void> {
  const {
    reloadSessionForReplay,
    getReplayTargetsForRoot,
    replayTargetsForAllRoots,
    refreshSessionRelatedFiles,
    handleSessionStreamDone,
    handleSessionStream,
    handleSlashCommandStream,
    handleSlashCommandDone,
    handleFileChanged,
    handleFileChangedBatch,
  } = local;
  const {
    refs: {
      actionHandlersRef,
      boundSessionByRootRef,
      currentRootIdRef,
      currentRootNodeIdRef,
      drawerSessionByRootRef,
      managedRootIdsRef,
      optimisticDequeuedIdsRef,
      pendingRequestRef,
      queueFrozenBySessionRef,
      queuedMessagesBySessionRef,
      selectedSessionRef,
      sessionCacheRef,
      sessionsRef,
    },
    setters: {
      setDrawerSessionForRoot,
      setGitHubImportState,
      setMultiProjectSessionGroups,
      setMultiProjectSessionPending,
      setProjectAddMode,
      setQueueVersion,
      setAgentsVersion,
      setStatus,
      setUpdateState,
    },
    actions: {
      bumpCacheVersion,
      getNodeIdForRoot,
      loadManagedRootPayloads,
      markSessionStale,
      playNotificationSound,
      refreshManagedRoots,
      refreshMultiProjectReplyingSessions,
      resolveRootForSessionKey,
      scheduleMultiProjectSessionReload,
      scheduleSessionListReload,
      updateSessionAgentForKey,
    },
    values: {
      handleImportedSessionConfirmed,
      multiProjectSessionsEnabled,
      rootSessionKey,
      scopedRootKey,
      t,
    },
  } = ctx;
  const handleSteerResult = createSteerResultHandler(ctx, reloadSessionForReplay);
  // 断线自愈：新会话的 accepted 回包丢了，绑定就永远停在 `pending-*`，之后每条消息
  // 都会再开一个新会话（2026-11 fn 上实测的用户症状）。重连时用原 request_id 重放，
  // 服务端只回首次解析出的会话键、不重复跑回合。见 pendingDraftRecovery.ts。
  const recoverOrphanedDraftsOnConnect = () => {
    void recoverOrphanedDrafts({
      pendingRequestRef,
      boundSessionByRootRef,
      scopedRootKey,
      send: (draft) =>
        sessionService.sendMessage(
          draft.rootId,
          undefined,
          draft.message,
          draft.mode,
          draft.agent,
          draft.model,
          draft.agentMode,
          draft.effort,
          draft.fastService,
          draft.context,
          draft.shell,
          draft.requestId,
        ),
    }).then(({ gaveUp }) => {
      if (!gaveUp.length) return;
      reportError("network.disconnected", t("session.draftKeyMissing"), {
        details: {
          rootIds: gaveUp.map((draft) => draft.rootId),
          requestIds: gaveUp.map((draft) => draft.requestId || ""),
        },
      });
    });
  };
  return {
      "ws.connecting": (event: any, payload: any) => {
          setStatus("connecting");
      },
      "ws.connected": (event: any, payload: any) => {
          setStatus("connected");
          const connectedNode = sessionService.nodeId?.trim();
          if (connectedNode) void refreshManagedRoots({ connectedNode });
          else void refreshManagedRoots();
          if (currentRootIdRef.current) {
            const newest = sessionsRef.current[0]?.updated_at || "";
            void scheduleSessionListReload(
              currentRootIdRef.current,
              newest ? { afterTime: newest } : { replace: true },
            );
          }
          if (multiProjectSessionsEnabled) {
            void refreshMultiProjectReplyingSessions();
            // Before publication useAppInit still owes us a full read.
            if (!connectedNode) scheduleMultiProjectSessionReload();
            else if (managedRootIdsRef.current.size) scheduleMultiProjectSessionReload(connectedNode);
          }
          replayTargetsForAllRoots();
          recoverOrphanedDraftsOnConnect();
      },
      "ws.reconnecting": (event: any, payload: any) => {
          setStatus("reconnecting");
      },
      "ws.reconnected": (event: any, payload: any) => {
          setStatus("connected");
          // 主动换节点只补目标节点。真正断线后仍需补齐可能错过的 root.changed。
          if (payload?.switchedNode) void refreshManagedRoots({ connectedNode: payload.switchedNode });
          else void refreshManagedRoots();
          // 重连只补当前 root：断线期间错过的流事件由 session.ready 的 reset 回放
          // 补齐，其他 root 的记忆会话标 stale、等切过去再拉。之前这里和
          // ws.connected 完全一样，于是每次网络抖动都要把每个 root 的 selected /
          // bound / drawer 会话各重拉一遍窗口（跨节点单次可达数百 KB），既费流量
          // 又会让正在看的会话闪一下。
          if (currentRootIdRef.current) {
            const newest = sessionsRef.current[0]?.updated_at || "";
            void scheduleSessionListReload(
              currentRootIdRef.current,
              newest ? { afterTime: newest } : { replace: true },
            );
          }
          if (multiProjectSessionsEnabled) {
            void refreshMultiProjectReplyingSessions();
          }
          replayTargetsForAllRoots(currentRootIdRef.current, event);
          recoverOrphanedDraftsOnConnect();
      },
      "ws.closed": (event: any, payload: any) => {
          setStatus(currentRootIdRef.current ? "reconnecting" : "disconnected");
      },
      "nodes.changed": (event: any, payload: any) => {
          void syncNodesFromServer().then((ns) => {
            try { applyNodesFromServer(ns as any); } catch {}
            // relay 行可能晚于启动探测出现；节点表变化后重试身份学习，才能与直连行合并。
            void learnNodeIdentitiesOnce();
          }).catch(() => {});
          void loadManagedRootPayloads().then(() => {
            if (multiProjectSessionsEnabled) {
              void refreshMultiProjectReplyingSessions();
              scheduleMultiProjectSessionReload();
            }
          }).catch(() => {});
      },
      "root.changed": (event: any, payload: any) => handleRootChanged(ctx, event, payload),
      "session.imported": (event: any, payload: any) => {
          const rootID =
            typeof payload?.root_id === "string" ? payload.root_id : "";
          const agentName =
            typeof payload?.agent === "string" ? payload.agent : "";
          const agentSessionID =
            typeof payload?.agent_session_id === "string"
              ? payload.agent_session_id.trim()
              : "";
          if (!rootID) {
            return;
          }
          if (rootID === currentRootIdRef.current) {
            void scheduleSessionListReload(rootID, { replace: true });
            handleImportedSessionConfirmed(agentSessionID, agentName);
          }
          if (multiProjectSessionsEnabled) {
            scheduleMultiProjectSessionReload(realtimeEventNode(payload));
          }
          return;
      },
      "session.created": (event: any, payload: any) => {
          const rootID =
            typeof payload?.root_id === "string" ? payload.root_id : "";
          if (rootID && rootID === currentRootIdRef.current) {
            void scheduleSessionListReload(rootID, { replace: true });
          }
          // 走合并窗口而不是直接重拉：created 是所有建会话路径的统一信号
          // （看板任务 / 定时任务 / 子会话 / fork），一次动作可能连发好几条，
          // 每次都裸调会逐节点扇出一次 /api/sessions?multi_root=1。
          if (rootID && multiProjectSessionsEnabled) {
            scheduleMultiProjectSessionReload(realtimeEventNode(payload));
          }
          return;
      },
      // worktree 搬回主 checkout 后强制刷新。
      "session.repointed": (event: any, payload: any) => {
          const rootID = typeof payload?.root_id === "string" ? payload.root_id : "";
          const sessionKey =
            typeof payload?.session_key === "string" ? payload.session_key : "";
          if (!rootID || !sessionKey) return;
          markSessionStale(rootID, sessionKey);
          if (getReplayTargetsForRoot(rootID).includes(sessionKey)) {
            void reloadSessionForReplay(rootID, sessionKey);
          }
          return;
      },
      // 服务端在 `session.ready` 之后回的整批快照前，先发这一帧（见 session.ts 的
      // emitDecrypted：批处理帧在那里被拆成「一帧 reset + N 帧单事件」，两条分发路径
      // 从此只有一种形状）。
      //
      // **reset 的全部语义就是「清空瞬时尾巴」。** 清完之后紧接着应用的快照事件，
      // 作用对象必然是一个已知为空的尾巴，所以结果 = 该轮事件列表的纯函数，
      // 与客户端此前见过什么、有没有漏收无关。重复渲染那一整类 bug 由此在结构上消失。
      "session.stream.reset": (event: any, payload: any) => {
          const wsPayloadNid = String((payload as any)?._nodeId || (payload as any)?.nodeId || "").trim();
          const wsCurNid = String(currentRootNodeIdRef.current || "").trim();
          if (wsPayloadNid && wsCurNid && wsPayloadNid !== wsCurNid) { return; }
          const rootID = typeof payload?.root_id === "string" ? payload.root_id : "";
          const sessionKey =
            typeof payload?.session_key === "string" ? payload.session_key : "";
          if (!rootID || !sessionKey) return;
          discardPendingSessionChunks(wsPayloadNid || getNodeIdForRoot(rootID) || wsCurNid, rootID, sessionKey);
          const cacheKey = rootSessionKey(rootID, sessionKey);
          const cached = sessionCacheRef.current[cacheKey];
          if (!cached || cached.key !== sessionKey) return;
          const next = dropTransientExchanges(cached as Session) as Session;
          if (next === cached) return;
          sessionCacheRef.current[cacheKey] = next;
          bumpCacheVersion();
          return;
      },
      "session.tail.updated": (_, payload) => handleSessionStream({
        ...payload, event: {type: "tail_committed", timestamp: payload.updated_at},
      }),
      "session.stream": (_, payload) => handleSessionStream(payload),
      "session.slash_command.stream": (event: any, payload: any) => {
          handleSlashCommandStream(payload);
      },
      "session.slash_command.done": (event: any, payload: any) => {
          handleSlashCommandDone(payload);
      },
      "session.queue.updated": (event: any, payload: any) => {
          const rootID =
            typeof payload?.root_id === "string" ? payload.root_id : "";
          const sessionKey =
            typeof payload?.session_key === "string" ? payload.session_key : "";
          if (!rootID || !sessionKey) {
            return;
          }
          const incomingQueue = Array.isArray(payload?.queue)
            ? (payload.queue.filter(
                (item: any) =>
                  item &&
                  typeof item.id === "string" &&
                  typeof item.content === "string",
              ) as SessionQueueItem[])
            : [];
          const nodeId = realtimeEventNode(payload);
          const cacheKey = nodeId ? scopeSessionKey(nodeId, rootID, sessionKey) : rootSessionKey(rootID, sessionKey);
          const hidden = optimisticDequeuedIdsRef.current[cacheKey];
          const queue = hidden && hidden.size > 0
            ? incomingQueue.filter((item) => !hidden.has(item.id))
            : incomingQueue;
          queueFrozenBySessionRef.current[cacheKey] = payload?.queue_frozen === true;
          if (hidden) {
            for (const queueId of Array.from(hidden)) {
              if (!incomingQueue.some((item) => item.id === queueId)) {
                hidden.delete(queueId);
              }
            }
            if (hidden.size === 0) {
              delete optimisticDequeuedIdsRef.current[cacheKey];
            }
          }
          updateSteerPreviews(cacheKey, queue);
          queuedMessagesBySessionRef.current[cacheKey] = queue;
          setQueueVersion((v) => v + 1);
          return;
      },
      "session.queue.steer_result": handleSteerResult,
      "session.accepted": (event: any, payload: any) => handleSessionAccepted(ctx, event, payload),
      "session.error": (event: any, payload: any) => {
          const receiptId = typeof payload?.request_id === "string" ? payload.request_id : "";
          if (receiptId) rejectComposerReceipt(receiptId);
          if (payload?.queue_send_now_failed) { alertDialog(translateNow("action.queueSendNowFailed")); return; }
          {
            const wsPayloadNid = String((payload as any)?._nodeId || (payload as any)?.nodeId || "").trim();
            const wsCurNid = String(currentRootNodeIdRef.current || "").trim();
            if (wsPayloadNid && wsCurNid && wsPayloadNid !== wsCurNid) { return; }
          }
          const requestId =
            typeof payload?.request_id === "string" ? payload.request_id : "";
          const pending = requestId
            ? pendingRequestRef.current[requestId]
            : null;
          if (!requestId || !pending) {
            console.warn("[session/ws] error_without_pending", { requestId, payloadSessionKey: typeof payload?.session_key === "string" ? payload.session_key : null });
            return;
          }
          console.warn("[session/ws] error", { requestId, rootId: pending.rootId, sessionKey: pending.sessionKey || null, tempKey: pending.tempKey || null });
          delete pendingRequestRef.current[requestId];
          const targetKey = pending.tempKey || "";
          const failedKey = pending.sessionKey || targetKey;
          const rootID = pending.rootId;
          if (pending.previousAgentConfig) {
            if (!revertFailedAgent({
              sessionCacheRef, rootSessionKey, getNodeIdForRoot,
              sessionWrites: ctx.setters.sessionWrites, setMultiProjectSessionGroups, updateSessionAgentForKey,
            }, pending)) return;
            bumpCacheVersion();
          }
          if (failedKey) {
            setMultiProjectSessionPending(rootID, failedKey, false);
            playNotificationSound("error");
          }
          const latestDrawer = drawerSessionByRootRef.current[scopedRootKey(rootID)];
          if (targetKey && latestDrawer?.key === targetKey) {
            const exchanges = Array.isArray((latestDrawer as any).exchanges)
              ? ((latestDrawer as any).exchanges as Exchange[]).map(
                  (exchange) =>
                    isSamePendingEcho(exchange, pending)
                      ? { ...exchange, pending_ack: false }
                      : exchange,
                )
              : [];
            setDrawerSessionForRoot(rootID, {
              ...(latestDrawer as any),
              exchanges,
            } as Session);
          }
          return;
      },
      "session.done": (event: any, payload: any) => {
          const wsPayloadNid = String((payload as any)?._nodeId || (payload as any)?.nodeId || (payload as any)?.session?._nodeId || "").trim();
          const wsCurNid = String(currentRootNodeIdRef.current || "").trim();
          if (wsPayloadNid && wsCurNid && wsPayloadNid !== wsCurNid) { return; }
          const sessionKey =
            typeof payload?.session_key === "string" ? payload.session_key : "";
          const rootID =
            typeof payload?.root_id === "string" && payload.root_id
              ? payload.root_id
              : resolveRootForSessionKey(sessionKey) ||
                currentRootIdRef.current ||
                "";
          if (rootID && sessionKey) {
            const nodeId = wsPayloadNid || getNodeIdForRoot(rootID) || wsCurNid;
            const completion = applyTurnCompletion(ctx, nodeId, rootID, sessionKey, payload);
            if (!completion) return;
            if (completion === true) {
              // 子会话（fork）与任务内部步骤（silent 工作流节点）完成不响提示音，只主会话响。
              const foundSession =
                (sessionsRef.current || []).find((s: any) => String(s?.key || s?.session_key || "") === sessionKey) ||
                (String(selectedSessionRef.current?.key || selectedSessionRef.current?.session_key || "") === sessionKey
                  ? selectedSessionRef.current
                  : null);
              const isChildSession = payload.subSession === true || !!String((foundSession as any)?.parent_session_key || "").trim();
              const isSilentTurn = (payload as any)?.silent === true;
              // 未读只标「没在看的那条」：正开着的会话用户已经看到了，标了还得再点一次才灭。
              const viewing =
                document.visibilityState === "visible" &&
                String(selectedSessionRef.current?.key || selectedSessionRef.current?.session_key || "") === sessionKey;
              if (!viewing) unreadCompletedAdd(unreadKey(nodeId, rootID, sessionKey));
              if (viewing && !isChildSession && !isSilentTurn) {
                // 正看着这条完成 = 已读；其他设备靠既有轮询收到回执后撤掉提示。
                void sessionService.markCompletionRead(rootID, sessionKey, nodeId);
              }
            }
            noteSessionCompletion(rootSessionKey(rootID, sessionKey));
            setMultiProjectSessionPending(rootID, sessionKey, false);
            // 重锚定已并入这次收尾（handleSessionStreamDone 内部按 replay 目标判断），
            // 不再在这里单独猜一遍「此刻还在不在流」—— 那个时序代理在监听者里恒为
            // true，于是正常回合的重锚定恒被跳过，而尾巴又已被清 ⇒ 正文当场消失。
            // 见 docs/archive/specs/session-streaming-rework.md §6.2。
            handleSessionStreamDone(rootID, sessionKey);
            // 会话刚结束，服务端 updated_at/context_window 已持久化。
            // afterTime 增量会被"updated_at 严格大于旧 newest"排除刚结束的会话（竞态），
            // 必须 replace 全量重拉才能带上最新 meta。频率低 + 300ms debounce，成本可接受。
            void scheduleSessionListReload(rootID, { replace: true });
            if (multiProjectSessionsEnabled) {
              scheduleMultiProjectSessionReload(realtimeEventNode(payload));
            }
          } else if (currentRootIdRef.current) {
            void scheduleSessionListReload(currentRootIdRef.current, {
              replace: true,
            });
            if (multiProjectSessionsEnabled) {
              void refreshMultiProjectReplyingSessions();
              scheduleMultiProjectSessionReload(realtimeEventNode(payload));
            }
          }
          return;
      },
      "session.user_message": (event: any, payload: any) => handleSessionUserMessage(ctx, event, payload),
      ...createRealtimeWsTaskHandlers(ctx),
      "file.changed.batch": (event: any, payload: any) => {
          handleFileChangedBatch(payload);
      },
      "file.changed": (event: any, payload: any) => {
          handleFileChanged(payload);
      },
      "agent.status.changed": (event: any, payload: any) => {
          setAgentsVersion((v) => v + 1);
      },
      "app.update": (event: any, payload: any) => {
          setUpdateState(normalizeUpdateState(payload?.state as UpdateState));
      },
      "github.import": (event: any, payload: any) => {
          const status = (payload?.status || {}) as any;
          const taskID = typeof status?.task_id === "string" ? status.task_id : "";
          if (!taskID) {
            return;
          }
          setGitHubImportState((prev: GitHubImportState) => {
            if (prev.taskId && prev.taskId !== taskID) {
              return prev;
            }
            const nextStatus = String(status?.status || "");
            const done = nextStatus === "done";
            const failed = nextStatus === "failed";
            return {
              ...prev,
              taskId: taskID,
              status: nextStatus,
              message: String(status?.message || ""),
              running: !done && !failed,
              submitting: false,
              done,
              error: failed ? String(status?.message || t("root.githubImportFailed")) : "",
            };
          });
          if (String(status?.status || "") === "done") {
            setProjectAddMode(null);
            void refreshManagedRoots();
            const rootID = typeof status?.root_id === "string" ? status.root_id : "";
            if (rootID) {
              void actionHandlersRef.current.open_dir({
                path: rootID,
                root: rootID,
                isRoot: true,
              });
            }
          }
          return;
      },
    ...createSessionMetaHandlers(ctx, local),
  };
}
