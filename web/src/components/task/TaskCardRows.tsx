import React from "react";
import { useI18n } from "../../i18n/index";
import { parseTaskSessionErrorDetails, parseTaskSessionErrorMessage, taskStatusColor, taskStatusLabel } from "../../app/appTask";
import { AgentIcon } from "../agent/AgentIcon";
import { ModeIcon } from "../agent/ModeIcon";
import { NoWorktreeIcon } from "../common/NoWorktreeIcon";
import { renderToolIcon } from "../stream/toolCallIcons";
import { summaryPlainText } from "../../shared/summaryText";
import { formatCompactTime } from "../../shared/datetime";
import type { KanbanTask } from "../../shared/taskTypes";
import type { SessionPresentationSummary } from "../../shared/sessionPresentationTypes";
import type { TaskCardAction } from "./taskBoardTypes";
export type { TaskCardAction } from "./taskBoardTypes";
import { reportTaskNotice } from "../../app/taskNotice";
import { TaskCardFinishButton } from "./TaskCardFinishButton";
import { TASK_ACTION_BUTTON_META, taskActionButtons } from "./taskCardActions";
import { taskActionIcons } from "./taskActionIcons";
import { taskTodoEntries, type TaskTodoEntry } from "./taskTodoModel";
import { filterUnseenTodoEntries, isResultAcked, useTaskCardAck } from "./taskCardAck";
import { attentionSeverityColor, normalizeAttentionSeverity } from "./attentionSeverity";
import {
  taskCardSurfaceStyle,
  TASK_CONTROL_GAP,
  TaskRouterAlertIcon,
  TaskRouterAskIcon,
  TaskSessionErrorIcon,
  taskActionIconStyle,
  taskAuxBadgeStyle,
  taskAuxIconScaleStyle,
  taskCardIconButtonStyle,
  taskReplyPulseStyle,
  taskWorktreeTagStyle,
  type WorktreeTagState,
} from "./taskIcons";
import { WorkspaceTaskMeta } from "../workspace/WorkspaceTaskMeta";
import { HumanGateNodeIcon } from "./WorkflowNodeIcons";

/**
 * 「· + 内容」合成一个 flex item。
 *
 * 裸的「·」自己是独立 flex item，换行时可能被留在上一行末尾、把它后面的阶段/状态
 * 推到下一行 —— 排出来就是行首一个孤零零的「· worktree」（实测 161px 卡上必现）。
 * 旧的 nowrap 单行挤不出这种形态，是开了 flexWrap 才有的。合成一对就永不拆散。
 * 不能改用 ::before 伪元素（那样更干净）—— 那需要 className，而本卡的字号必须留在
 * 行内 style 里：index.css 的分区缩放靠 [style*="font-size: Npx"] 属性选择器。
 */
const taskMetaPairStyle: React.CSSProperties = {
  display: "inline-flex",
  alignItems: "center",
  gap: "5px",
  flex: "0 1 auto",
  minWidth: 0,
};


/** 看板和工作台共用的任务卡标题与元信息。 */
function TaskCardHeading({ task, taskName, projectName, statusText, children, workspaceColor }: {
  workspaceColor?: string;
  task: KanbanTask;
  taskName: string;
  projectName?: string;
  statusText?: string;
  children?: React.ReactNode;
}) {
  const { t } = useI18n();
  const numberLabel = task.task_number ? `#${task.task_number}` : "";
  // create_worktree 是创建意愿，实际状态取决于是否建过、路径及目录是否仍存在。
  const worktreeEnabled = task.create_worktree === true;
  const hasWorktreePath = worktreeEnabled && !!task.worktree_path;
  const worktreeMissing = worktreeEnabled && task.worktree_missing === true;
  const worktreeBuilt = worktreeEnabled && (task.worktree_built === true || hasWorktreePath);
  const worktreeGone = worktreeBuilt && (!hasWorktreePath || worktreeMissing);
  // 三档：从来没建（amber 禁止符）、建着（绿）、收尾拆掉了（灰「已收尾」）。
  const worktreeTagState: WorktreeTagState = worktreeGone
    ? "finished"
    : hasWorktreePath
      ? "enabled"
      : "none";
  const worktreeTagTitle = worktreeTagState === "finished"
    ? t("task.worktreeFinishedTitle")
    : worktreeTagState === "enabled"
      ? t("task.worktreeTitle")
      : t("task.noWorktreeTitle");
  return (
    <>
      <span
        style={{
          display: "flex",
          alignItems: "center",
          gap: "5px",
          flexWrap: workspaceColor === undefined ? "wrap" : "nowrap",
          minWidth: 0,
          color: "var(--text-secondary)",
          fontSize: "11px",
          fontWeight: 500,
          lineHeight: "16px",
          fontVariantNumeric: "tabular-nums",
        }}
      >
        {workspaceColor !== undefined ? (
          <WorkspaceTaskMeta number={numberLabel} project={projectName} color={workspaceColor}
            state={worktreeTagState} label={worktreeTagTitle}>{children}</WorkspaceTaskMeta>
        ) : <>
          {projectName && (
            <span title={projectName} style={{ maxWidth: "100%", overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap", fontWeight: 600 }}>
              {projectName}
            </span>
          )}
          {numberLabel ? <span style={{ color: "color-mix(in srgb, var(--accent-color) 75%, var(--text-color))", fontWeight: 650 }}>{numberLabel}</span> : null}
          {statusText && (
            <span style={taskMetaPairStyle}>
              {(numberLabel || projectName) && <span style={{ flex: "0 0 auto", opacity: 0.55 }}>·</span>}
              <span data-status={task.status} style={{ color: taskStatusColor(task.status || ""), fontWeight: 500 }}>
                {statusText}
              </span>
            </span>
          )}
          {children}
          <span
            title={worktreeTagTitle}
            aria-label={worktreeTagTitle}
            style={taskWorktreeTagStyle(worktreeTagState)}
          >
            {worktreeTagState === "enabled" ? null : <NoWorktreeIcon />}
            {worktreeTagState === "finished" ? t("task.worktreeFinishedLabel") : "worktree"}
          </span>
        </>}
      </span>
      <span
        title={taskName}
        style={{
          marginTop: "4px",
          fontSize: "13px",
          lineHeight: "19px",
          minHeight: workspaceColor !== undefined ? 38 : undefined,
          textWrap: "balance",
          fontWeight: 600,
          color: "var(--text-color)",
          display: "-webkit-box",
          WebkitLineClamp: 2,
          WebkitBoxOrient: "vertical",
          overflow: "hidden",
          overflowWrap: "anywhere",
        }}
      >
        {taskName}
      </span>
    </>
  );
}

export type TaskCardRowsProps = {
  task: KanbanTask;
  onOpen: () => void;
  selected?: boolean;
  projectName?: string;
  /** 编号/名字/阶段名回退用；工作台跨项目时没有「当前任务」概念，传空串即可 */
  taskNameFallback?: string;
  /** 正文是否渲染在两行之间。默认不渲染 —— 工作台只扫读，正文去项目看板看。 */
  children?: React.ReactNode;
  sessionKeys: string[];
  sessionByKey: Record<string, SessionPresentationSummary>;
  getNodeColor: (rootId: string) => string | null;
  /** 没有就传 0/空串 —— 看板的「跳到这一列」是它自己的滚动行为 */
  onOpenSession: (sessionKey: string, rootId: string, taskId: string) => void;
  onMove: (task: KanbanTask, action: TaskCardAction) => void;
  workspace?: boolean;
  showStatus?: boolean;
  /** fail 状态已由状态文字表达时，别再在操作行重复一个错误入口 */
  hideSessionError?: boolean;
};

/** 看板卡片的元信息、标题、输入预览、提醒和操作。 */
export function TaskCardRows({
  task,
  onOpen,
  selected = false,
  projectName,
  taskNameFallback = "",
  children,
  sessionKeys,
  sessionByKey,
  getNodeColor,
  onOpenSession,
  onMove,
  workspace = false,
  showStatus = false,
  hideSessionError = false,
}: TaskCardRowsProps) {
  const { t } = useI18n();
  const nodeColor = getNodeColor(String(task.root_id || "")) || "";
  const sessionPending = sessionKeys.some((key) => !!sessionByKey[key]?.pending);
  const sessionErrorRaw = task.last_error || "";
  const sessionError = parseTaskSessionErrorMessage(sessionErrorRaw);
  const sessionErrorDetails = parseTaskSessionErrorDetails(sessionErrorRaw);
  // 统一待办/提醒入口：所有来源先归一到稳定活动/目标 ID，再按固定优先级去重。
  // 语义仍在服务端；这里只决定「画几个入口、按什么顺序」，不按标题/正文合并。
  // 打开即已读：过滤掉这张卡看过的稳定 todo 入口；换新 id 的提示仍会亮起。
  const cardAck = useTaskCardAck(String(task.id || ""));
  const todoEntries = filterUnseenTodoEntries(taskTodoEntries(task), cardAck);
  // 归档卡默认紧凑：长 attention 不进入默认视图（详情里仍完整保留）。
  const archived = Boolean(task.archived_at);
  const completedAtRaw = task.completed_at || task.updated_at || "";
  const completedAtText = formatCompactTime(completedAtRaw);
  const attentionEntry = archived ? null : todoEntries.find((entry) => entry.kind === "attention") || null;
  const latestAttentionText = attentionEntry?.body ? summaryPlainText(attentionEntry.body) : "";
  const latestAttentionTone = attentionSeverityColor(attentionEntry?.severity);
  const latestAttentionSeverity = normalizeAttentionSeverity(attentionEntry?.severity);
  // 摘要按纯文本渲染（S8）：卡片没有 Markdown 解析器，`**结论**`、反引号与表格
  // 原样显示就是一串符号。title 与正文同源，悬停看到的与卡片上的一致。
  const resultSummary = task.result_summary ? summaryPlainText(task.result_summary) : "";
  // 已看过且文本未变的结果不再显示；新一轮结果（文本变化）重新亮起。
  const resultAcked = workspace || isResultAcked(cardAck, task.result_summary);
  const reminderBadge = (
    entry: TaskTodoEntry,
  ): { id: string; key: string; label: string; icon: React.ReactNode; attention: boolean } | null => {
    switch (entry.kind) {
      case "worker_ask":
        return { id: entry.id, key: "ask_user", label: t("task.waitingUser"), icon: renderToolIcon("ask_user"), attention: entry.attention };
      case "gate":
        return {
          id: entry.id,
          key: "human_gate",
          label: entry.nodeName
            ? t("task.pendingApprovalGateTitle", { node: entry.nodeName })
            : t("task.pendingApprovalGate"),
          icon: <HumanGateNodeIcon size={15} />,
          attention: entry.attention,
        };
      case "router_question":
        return {
          id: entry.id,
          key: "router_ask",
          label: entry.question
            ? t("task.routerAskWaitingTitle", { question: entry.question })
            : t("task.routerAskWaiting", { count: String(entry.count || 1) }),
          icon: <TaskRouterAskIcon />,
          attention: entry.attention,
        };
      case "router_alert":
        return {
          id: entry.id,
          key: entry.key || "router_interrupted",
          label: t(entry.labelKey || "task.routerAlertInterrupted", { count: String(entry.count || 1) }),
          icon: <TaskRouterAlertIcon color={entry.key === "router_interrupted" ? "#ef4444" : undefined} />,
          attention: entry.attention,
        };
      default:
        return null;
    }
  };
  const notices = workspace ? [sessionError, ...sessionErrorDetails, latestAttentionText] : [];
  const auxBadges = todoEntries.flatMap(entry => {
    const badge = reminderBadge(entry);
    if (!badge) return [];
    if (workspace && entry.kind === "router_alert") {
      notices.push(badge.label);
      return [];
    }
    return [badge];
  });
  const noticeText = [...new Set(notices.filter(Boolean))].join("\n");
  const markers = auxBadges.length > 0 ? (
    <span style={{ display: "inline-flex", alignItems: "center", gap: 2, flexWrap: workspace ? "nowrap" : "wrap" }}>
      {auxBadges.map(badge => (
        <span key={badge.id} data-badge-key={badge.key} data-todo-id={badge.id}
          title={badge.label} aria-label={badge.label} style={taskAuxBadgeStyle(badge.attention)}>
          <span style={taskAuxIconScaleStyle()}>{badge.icon}</span>
        </span>
      ))}
    </span>
  ) : null;
  const statusText = taskStatusLabel(task.status || "", t);
  // 与详情共用动作判据，终态仍有工作树的任务也能执行收尾。
  const buttons = taskActionButtons(task);
  const taskName = task.name || task.task_template_name || taskNameFallback || t("task.unnamed");
  const title = task.task_template_name || taskNameFallback || t("task.defaultTitle");
  return (
    <article
      tabIndex={0}
      onClick={onOpen}
      onKeyDown={(event) => {
        if (event.target === event.currentTarget && (event.key === "Enter" || event.key === " ")) {
          event.preventDefault();
          onOpen();
        }
      }}
      style={{ ...taskCardSurfaceStyle(task, selected), ...(workspace && { padding: "9px 8px 6px" }) }}
    >
      {sessionPending && !workspace ? (
        <span
          aria-label={t("task.replying")}
          title={t("task.replying")}
          style={taskReplyPulseStyle(nodeColor || undefined)}
        />
      ) : null}
      <TaskCardHeading task={task} taskName={taskName} projectName={projectName} workspaceColor={workspace ? nodeColor : undefined} statusText={showStatus ? statusText : undefined}>
        {workspace && markers}
        {showStatus && task.status === "cancelled" && sessionError ? (
          <button
            type="button"
            title={t("task.viewError")}
            aria-label={t("task.viewTaskError")}
            onClick={(event) => {
              event.stopPropagation();
              reportTaskNotice(title, sessionError, sessionErrorDetails);
            }}
            style={{ ...taskCardIconButtonStyle("warning"), width: "16px", height: "16px" }}
          >
            <TaskSessionErrorIcon />
          </button>
        ) : null}
        {/* 归档卡默认紧凑：只补完成时间，不重复过程信息。 */}
        {archived && completedAtText ? (
          <span
            data-testid="task-card-completed-at"
            data-completed-at={completedAtRaw}
            title={t("task.archivedCompletedAt", { time: completedAtText })}
            style={{ ...taskMetaPairStyle, flex: "0 0 auto", color: "var(--text-secondary)" }}
          >
            {t("task.archivedCompletedAt", { time: completedAtText })}
          </span>
        ) : null}
      </TaskCardHeading>
      {/* 归档卡默认紧凑：正文与过程细节留在详情里，不在卡面重复。打开过的卡同理。 */}
      {archived || cardAck?.body ? null : children}
      {!workspace && latestAttentionText ? (
        <div
          data-testid="task-card-attention"
          data-severity={latestAttentionSeverity}
          title={latestAttentionText}
          style={{
            marginTop: "6px",
            display: "flex",
            alignItems: "flex-start",
            gap: "5px",
            minWidth: 0,
          }}
        >
          <span style={{ fontSize: "11px", lineHeight: "16px", fontWeight: 600, color: latestAttentionTone, flex: "0 0 auto" }}>
            {t("task.activity.type.attention")}
          </span>
          <span
            style={{
              color: latestAttentionTone,
              fontSize: "11px",
              lineHeight: "16px",
              display: "-webkit-box",
              WebkitLineClamp: 2,
              WebkitBoxOrient: "vertical",
              overflow: "hidden",
              wordBreak: "break-word",
              overflowWrap: "anywhere",
            }}
          >
            {latestAttentionText}
          </span>
        </div>
      ) : null}
      {resultSummary && !resultAcked ? (
        <div
          data-testid="task-card-result"
          title={resultSummary}
          style={{
            marginTop: "6px",
            fontSize: "11px",
            lineHeight: "16px",
            color: "var(--text-secondary)",
            // 看板卡与工作台卡宽度都窄；3 行足够看出「做到了什么」，全文点进详情。
            // 归档卡更紧凑：只留 2 行简短摘要，收尾长文本去详情看。
            display: "-webkit-box",
            WebkitLineClamp: archived ? 2 : 3,
            WebkitBoxOrient: "vertical",
            overflow: "hidden",
            wordBreak: "break-word",
            overflowWrap: "anywhere",
            whiteSpace: "pre-wrap",
          }}
        >
          {resultSummary}
        </div>
      ) : null}
      <div style={{ marginTop: "8px", paddingTop: "6px", borderTop: "1px solid color-mix(in srgb, var(--text-secondary) 14%, transparent)", display: "flex", alignItems: "center", justifyContent: "space-between", gap: "4px", flexWrap: "wrap", ...(workspace && { gap: 0, flexWrap: "nowrap", minHeight: 22 }) }}>
        <div style={{ display: "flex", alignItems: "center", gap: workspace ? 0 : "4px", flexWrap: workspace ? "nowrap" : "wrap", minWidth: 0 }}>
          {noticeText && (
            <button type="button" title={noticeText} aria-label={t("task.activity.type.attention")}
              onClick={event => { event.stopPropagation(); reportTaskNotice(taskName, noticeText); }}
              style={{ ...taskCardIconButtonStyle("warning"), flexShrink: 0 }}>
              <TaskSessionErrorIcon />
            </button>
          )}
          {sessionKeys.length > 0 ? (
            sessionKeys.map((sessionKey, sessionIndex) => {
              const session = sessionByKey[sessionKey] || null;
              return (
                <button
                  key={`${task.id}-${sessionKey}`}
                  type="button"
                  title={session?.name || t("task.openSession", { index: sessionIndex + 1 })}
                  aria-label={t("task.openSession", { index: sessionIndex + 1 })}
                  onClick={(event) => {
                    event.stopPropagation();
                    onOpenSession(sessionKey, task.root_id || "", task.id);
                  }}
                  style={taskCardIconButtonStyle()}
                >
                  <span
                    style={{
                      position: "relative",
                      width: "18px",
                      height: "18px",
                      display: "inline-flex",
                      alignItems: "center",
                      justifyContent: "center",
                    }}
                  >
                    <ModeIcon type="task" size={16} />
                    <span
                      style={{
                        position: "absolute",
                        right: "-2px",
                        bottom: "-2px",
                        width: "10px",
                        height: "10px",
                        borderRadius: "999px",
                        background: "var(--content-bg, #fff)",
                        border: "1px solid rgba(255,255,255,0.9)",
                        display: "flex",
                        alignItems: "center",
                        justifyContent: "center",
                        overflow: "hidden",
                      }}
                    >
                      <AgentIcon
                        agentName={session?.agent || ""}
                        style={{ width: "10px", height: "10px", display: "block" }}
                      />
                    </span>
                  </span>
                </button>
              );
            })
          ) : null}
          {!workspace && sessionError && !hideSessionError ? (
            <button
              type="button"
              title={t("task.viewError")}
              aria-label={t("task.viewTaskSessionError")}
              onClick={(event) => {
                event.stopPropagation();
                reportTaskNotice(title, sessionError, sessionErrorDetails);
              }}
              style={taskCardIconButtonStyle("warning")}
            >
              <TaskSessionErrorIcon />
            </button>
          ) : null}
          {!workspace && markers}
        </div>
        {/* 动作行与详情 header 同源：键序来自 taskActionButtons，文案与配色来自
            TASK_ACTION_BUTTON_META。未结束 → 收尾/暂停/恢复/完成/取消；
            终态 → 收尾/返回/归档/删除；归档 → 返回/取消归档/删除。 */}
        {/* 换行后靠 marginLeft:auto 仍贴右（space-between 在单行时本来也等效） */}
        {/* 键间距与详情 header 同一条 TASK_CONTROL_GAP；按钮自身 flexShrink:0
            （见 taskActionIconStyle），窄卡上也保持 22×22。 */}
        <div style={{ display: "flex", justifyContent: "flex-end", gap: TASK_CONTROL_GAP, marginLeft: "auto", ...(workspace && { gap: 0 }) }}>
          {buttons.map((key) => {
            if (key === "finish-worktree") {
              return <TaskCardFinishButton key={key} task={task} onMove={onMove} />;
            }
            const meta = TASK_ACTION_BUTTON_META[key];
            return (
              <button
                key={key}
                type="button"
                title={t(meta.labelKey)}
                aria-label={t(meta.labelKey)}
                onClick={(event) => {
                  event.stopPropagation();
                  onMove(task, key);
                }}
                style={taskActionIconStyle(meta.tone)}
              >
                {taskActionIcons[key]}
              </button>
            );
          })}
        </div>
      </div>
    </article>
  );
}
