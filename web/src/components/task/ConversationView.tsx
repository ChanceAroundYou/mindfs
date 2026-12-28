import { useEffect, useRef, useState } from "react";
import type React from "react";
import { useI18n } from "../../i18n/index";
import type { Locale } from "../../i18n/types";
import { useTaskTranscript } from "../../hooks/useTaskTranscript";
import { useTaskMessageQueue } from "../../hooks/useTaskMessageQueue";
import { useTaskMessageSend } from "../../hooks/useTaskMessageSend";
import { usePendingAttachments } from "../action/usePendingAttachments";
import { composerDraftKey, readComposerDraft, writeComposerDraft, draftVersion, clearComposerDraft } from "../action/composerDraft";
import type { WorkflowChoice } from "../../shared/taskComments";
import type { AgentStatus } from "../../shared/agentTypes";
import type { TaskMessage, TranscriptTurn } from "../../shared/taskMessages";
import { visibleTranscriptTurns } from "../../shared/taskMessages";
import { with1MSuffix } from "../../shared/modelName";
import { TaskMessageInput } from "./TaskMessageInput";
import {
  switchTaskAgent,
  toggleTaskLongContext,
  type TaskTurnChoice,
} from "./taskTurnSelection";
import { TranscriptMessage } from "./TranscriptMessage";
import { QueuedMessageList } from "./QueuedMessageList";
import { ScrollToBottomButton } from "../common/ScrollToBottomButton";
import { alignPanelToBottom, findScrollableAncestor } from "./conversationScroll";
import { useConversationJumpToLatest } from "./useConversationJumpToLatest";
import { useComposerBottomPin } from "./useComposerBottomPin";
import { useComposerKeyboardReveal } from "./useComposerKeyboardReveal";

import type { KanbanTask } from "../../shared/taskTypes";
import { TaskPendingAskCard } from "./TaskPendingAskCard";

export type ConversationMessagesProps = {
  task?: KanbanTask;
  nodeId?: string;
  onAnswered?: () => void;
  turns: TranscriptTurn[];
  locale: Locale;
  loading?: boolean;
  error?: string | null;
  onReload?: () => void;
  projectManaged?: boolean;
};

export function ConversationMessages({
  task, nodeId, onAnswered,
  turns,
  locale,
  loading,
  error,
  onReload,
  projectManaged,
}: ConversationMessagesProps) {
  const { t } = useI18n();
  // 同一时刻先展示消息再展示 Ask。缺失时间的请求放在末尾，不盖住历史。
  const rows = [
    ...turns.map(turn => ({ time: turn.timestamp, view: <TranscriptMessage key={turn.seq} turn={turn} locale={locale} /> })),
    ...(task?.pending_asks || []).map(ask => ({
      time: ask.created_at,
      view: task && <TaskPendingAskCard key={`${task.id}:${ask.id}`} task={task} item={ask}
        rootId={task.root_id} nodeId={nodeId} onAnswered={onAnswered} />,
    })),
  ];
  const time = (value?: string) => Date.parse(value || "") || Number.MAX_SAFE_INTEGER;
  rows.sort((a, b) => time(a.time) - time(b.time));
  return (
    <div
      data-testid="conversation-messages"
      style={{ display: "flex", flexDirection: "column", gap: 10 }}
    >
      {loading && (
        <div data-testid="conversation-loading" style={systemBodyStyle}>
          {t("task.conversation.loading")}
        </div>
      )}
      {error && (
        <div data-testid="conversation-error" style={systemBodyStyle}>
          <span>{error}</span>
          {onReload && (
            <button type="button" onClick={onReload} style={linkButtonStyle}>
              {t("task.conversation.retry")}
            </button>
          )}
        </div>
      )}
      {!loading && !error && rows.length === 0 && (
        <div data-testid="conversation-empty" style={systemBodyStyle}>
          {t(projectManaged ? "task.projectRun.emptyConversation" : "task.conversation.empty")}
        </div>
      )}
      {rows.map(row => row.view)}
    </div>
  );
}

export type ConversationViewProps = {
  task?: KanbanTask;
  taskId: string;
  projectManaged?: boolean;
  rootId: string;
  nodeId?: string;
  /** 任务已终态：输入框禁用。 */
  disabled?: boolean;
  /** 转录出现新的 Router 回复时通知父层刷新任务头。 */
  onAgentActivityChange?: () => void;
  /** Agent 目录；不传时输入栏不显示 Agent 选择器。 */
  agents?: AgentStatus[];
};

/**
 * 任务详情的对话流（S9）：数据源是 公开任务对话 + 留言队列，不再是活动流。
 *
 * - 历史与回复：GET /api/tasks/{id}/conversation，按 role 画用户/
 *   assistant 文本；system/internal 角色在 shared 层已滤掉。
 * - 发送：POST /api/tasks/{id}/messages（附件先上传成 token 再拼进正文）。
 * - 排队：GET/DELETE /api/tasks/{id}/messages，「立即执行」复用任务控制面 RunNow。
 * - 提问/审批：按发出时间插入公开对话
 *   （pending_asks 是单一来源，留言排队期间 Router 决定处理优先级）。
 *
 * 实时更新不订阅已退役的 task.activity.*：转录/队列各自订阅 task.updated 与
 * task.router.decision，断线重连（ws.reconnected）整表补拉。
 */
export function ConversationView({
  task,
  taskId,
  projectManaged,
  rootId,
  nodeId,
  disabled = false,
  onAgentActivityChange,
  agents,
}: ConversationViewProps) {
  const { t, locale } = useI18n();
  const transcript = useTaskTranscript({ rootId, taskId, nodeId });
  const queue = useTaskMessageQueue({ rootId, taskId, nodeId });
  const sender = useTaskMessageSend();
  const turns = visibleTranscriptTurns(transcript.transcript?.turns);

  // 输入框状态：正文、工作流选择、这一轮的 Agent/模型档位。
  const draftKey = composerDraftKey("task", nodeId || "", rootId, taskId);
  const draftKeyRef = useRef(draftKey);
  draftKeyRef.current = draftKey;
  const [body, setBody] = useState(() => readComposerDraft(draftKey));
  const updateBody = (text: string) => {
    writeComposerDraft(draftKey, text);
    setBody(text);
  };
  const [choice, setChoice] = useState<WorkflowChoice>("empty");
  const [versionId, setVersionId] = useState("");
  const [turn, setTurn] = useState<TaskTurnChoice>({ agent: "", model: "" });
  const [composerResetKey, setComposerResetKey] = useState(0);
  const {
    pendingAttachments,
    appendPendingAttachments,
    removePendingAttachment,
  } = usePendingAttachments(draftKey);

  useEffect(() => {
    setBody(readComposerDraft(draftKey));
    setComposerResetKey((key) => key + 1);
  }, [draftKey]);

  const scrollAnchorRef = useRef<HTMLDivElement>(null);
  const composerRef = useRef<HTMLDivElement>(null);
  // 输入区长高时把面板底部钉住：对话内容往上顶，下方胶囊与收尾区不掉出视口。
  useComposerBottomPin(composerRef, scrollAnchorRef);
  // 手机软键盘只压 visualViewport：焦点进入输入区或键盘弹起时把面板底部
  // （输入框 + 执行详情/监管记录胶囊）一起滚进可视区，避免被键盘盖住。
  useComposerKeyboardReveal(composerRef, scrollAnchorRef);
  const initialScrollKeyRef = useRef("");
  // 用户上翻后才出现的「回到底部」：显隐与收敛复用会话时间线那一份。
  const { visible: jumpVisible, jumpToLatest } = useConversationJumpToLatest(scrollAnchorRef, taskId);

  // 转录里出现新的 Router 回复时，任务头（进行中/已完成）跟着刷新。
  // 转录有独立补拉，任务头依赖 task.updated；丢一个就会出现
  // 「回复已完成、头部还写待开始」。这里只对最新一条 assistant 的身份变化反应。
  const lastAssistantRef = useRef("");
  useEffect(() => {
    const latest = turns.length > 0 ? turns[turns.length - 1] : null;
    if (!latest || latest.kind !== "assistant") return;
    const identity = `${latest.seq}:${latest.text.length}`;
    if (identity === lastAssistantRef.current) return;
    const previous = lastAssistantRef.current;
    lastAssistantRef.current = identity;
    // 首见不算变化（打开面板时历史已经在那），只认后续新增。
    if (previous) onAgentActivityChange?.();
  }, [turns, onAgentActivityChange]);

  // 打开详情时直接落到面板真正的底部：最新一条回复 + 输入框，以及桌面端位于
  // 对话下方的两个胶囊与收尾区（只对齐对话末尾会把它们留在视口外）。
  //
  // 只在「这个任务的内容第一次到齐」时滚一次：以首条转录 seq 作为这一轮的身份，
  // 任务切换或首拉完成会换 key；之后的新留言/流式回复不抢滚动位置（用户可能正在
  // 上翻历史）。布局稳定前重复对齐几帧；一旦发现用户已经上翻，立即让位。
  useEffect(() => {
    if (!transcript.transcript || turns.length === 0) return;
    const scrollKey = `${taskId}:${turns[0]?.seq ?? 0}`;
    if (initialScrollKeyRef.current === scrollKey) return;
    initialScrollKeyRef.current = scrollKey;
    const anchor = scrollAnchorRef.current;
    if (!anchor) return;
    let stopped = false;
    let frame = 0;
    let stable = 0;
    let lastHeight = -1;
    let lastApplied = -1;
    const step = () => {
      if (stopped) return;
      frame += 1;
      const scroller = findScrollableAncestor(anchor);
      if (scroller) {
        // 用户自己滚动了（位置不是上一次自己写下的值）：立即让位。
        if (lastApplied >= 0 && Math.abs(scroller.scrollTop - lastApplied) > 2) {
          stopped = true;
          return;
        }
        alignPanelToBottom(anchor);
        lastApplied = scroller.scrollTop;
        stable = scroller.scrollHeight === lastHeight ? stable + 1 : 0;
        lastHeight = scroller.scrollHeight;
      }
      if (frame < 24 && stable < 3) window.requestAnimationFrame(step);
    };
    window.requestAnimationFrame(step);
  }, [taskId, transcript.transcript, turns]);

  const handleAgentSwitch = (nextAgent: string, nextModel?: string) => {
    setTurn((prev) => switchTaskAgent(prev, nextAgent, nextModel, agents));
  };

  const handleLongContextChange = (next: boolean) => {
    setTurn((prev) => toggleTaskLongContext(prev, next, agents));
  };

  const handleSend = async (text: string) => {
    // The input flushes the editor synchronously before invoking this callback.
    const version = draftVersion(draftKey);
    const submittedAttachments = pendingAttachments.map((attachment) => attachment.id);
    try {
      await sender.send(
        taskId,
        rootId,
        {
          body: text,
          workflowChoice: choice,
          workflowVersionId: versionId,
          ...(turn.agent ? { agent: turn.agent } : {}),
          ...(turn.model ? { model: with1MSuffix(turn.model, !!turn.longContext) } : {}),
          ...(turn.effort ? { effort: turn.effort } : {}),
          ...(turn.fastService ? { fastService: turn.fastService } : {}),
          ...(turn.mode ? { mode: turn.mode } : {}),
          attachments: pendingAttachments,
        },
        nodeId,
      );
      const cleared = clearComposerDraft(draftKey, version);
      submittedAttachments.forEach(removePendingAttachment);
      if (draftKeyRef.current === draftKey) {
        if (cleared) {
          setBody("");
          setComposerResetKey((key) => key + 1);
        }
      }
      // 留言已进队列/已派发：立刻补拉两张表，不等 WS 回声。
      void transcript.reload();
      void queue.refresh();
      onAgentActivityChange?.();
    } catch {
      // 失败原因已由 sender 落在 sendError；草稿与附件保留，用户可改后重发。
    }
  };

  const handleCancelQueued = (message: TaskMessage) => {
    void queue.cancelMessage(message).catch(() => {
      // 取消失败原因已在 queue.error 展示。
    });
  };

  const handleRunNow = () => {
    void queue.runNow()
      .then(() => onAgentActivityChange?.())
      .catch(() => {
        // 失败原因已在 queue.error 展示。
      });
  };

  return (
    // 内部间距一律用显式 margin，不用父层 gap：「回到底部」浮层与滚动锚点都是
    // 零高度元素，gap 会在它们两侧各加一份，实测撑出死区（沿用旧活动流的口径）。
    <div
      data-testid="conversation-view"
      style={{ display: "flex", flexDirection: "column", minWidth: 0, maxWidth: "100%", flex: "1 0 auto" }}
    >
      <ConversationMessages
        projectManaged={projectManaged}
        task={task} nodeId={nodeId} onAnswered={onAgentActivityChange}
        turns={turns}
        locale={locale}
        loading={transcript.loading && turns.length === 0}
        // 重连补偿失败时不要把已经看到的对话换成整屏错误；只有首拉失败才让错误占位。
        error={turns.length === 0 ? transcript.error : null}
        onReload={() => void transcript.reload()}
      />

      <QueuedMessageList
        messages={queue.messages}
        cancellingId={queue.cancellingId}
        runningNow={queue.runningNow}
        error={queue.error}
        locale={locale}
        onCancel={handleCancelQueued}
        onRunNow={handleRunNow}
      />

      {/*
        「回到底部」浮在输入框上方。外层始终存在（零高度 + sticky），零高度又不带
        margin，所以按钮显隐不改变对话流的间距；内层用 absolute 定位，和会话浮层
        同一套位置与尺寸。
      */}
      <div
        style={{
          position: "sticky",
          bottom: 0,
          height: 0,
          zIndex: 5,
          pointerEvents: "none",
        }}
      >
        <div
          style={{
            position: "absolute",
            left: "50%",
            transform: "translateX(-50%)",
            bottom: 12,
            display: jumpVisible ? "flex" : "none",
            alignItems: "center",
            pointerEvents: "auto",
          }}
        >
          <ScrollToBottomButton
            label={t("session.jumpLatest")}
            onClick={jumpToLatest}
            testId="conversation-jump-latest"
          />
        </div>
      </div>

      <div aria-hidden style={{ flex: "1 1 auto", minHeight: 0 }} />
      {/* 输入框与对话流之间固定 16px；用 margin 而不是父层 gap，见容器上的注释。 */}
      <div ref={composerRef} style={{ marginTop: 16, minWidth: 0 }}>
        {disabled ? (
          <div
            data-testid="conversation-disabled"
            style={{
              fontSize: 12,
              color: "var(--text-secondary)",
              textAlign: "left",
              padding: "12px 0",
              borderTop: "1px solid var(--border-color)",
            }}
          >
            {t("task.conversation.disabled")}
          </div>
        ) : (
          <TaskMessageInput
            body={body}
            onBodyChange={updateBody}
            rootId={rootId}
            nodeId={nodeId}
            choice={choice}
            versionId={versionId}
            onWorkflowChange={(nextChoice, nextVersionId) => {
              setChoice(nextChoice);
              setVersionId(nextVersionId);
            }}
            sending={sender.sending}
            error={sender.sendError}
            resetKey={composerResetKey}
            agents={agents}
            agent={turn.agent || ""}
            model={turn.model || ""}
            effort={turn.effort || ""}
            longContext={!!turn.longContext}
            fastService={turn.fastService || ""}
            mode={turn.mode || ""}
            onAgentChange={handleAgentSwitch}
            onEffortChange={(next) => setTurn((prev) => ({ ...prev, effort: next || "" }))}
            onLongContextChange={handleLongContextChange}
            onFastServiceChange={(next) => setTurn((prev) => ({ ...prev, fastService: next || "" }))}
            onModeChange={(next) => setTurn((prev) => ({ ...prev, mode: next || "" }))}
            attachments={pendingAttachments}
            onAttachFiles={appendPendingAttachments}
            onRemoveAttachment={removePendingAttachment}
            uploadProgress={sender.uploadProgress}
            onCancelUpload={sender.cancelUpload}
            onSend={handleSend}
          />
        )}
      </div>

      {/* 滚动锚点：零高度、零 margin，只用来向上找滚动容器（见 conversationScroll.ts）。 */}
      <div ref={scrollAnchorRef} data-testid="conversation-scroll-anchor" aria-hidden style={{ height: 0 }} />
    </div>
  );
}

const systemBodyStyle: React.CSSProperties = {
  fontSize: 12,
  color: "var(--text-secondary)",
  textAlign: "left",
  minWidth: 0,
};

const linkButtonStyle: React.CSSProperties = {
  fontSize: 12,
  marginLeft: 8,
  padding: 0,
  border: 0,
  background: "transparent",
  color: "var(--accent, #2563eb)",
  cursor: "pointer",
};