import type { SteerMode } from "../../shared/sessionTypes";
import type { ReceiptCallback } from "../../app/composerReceipts";
import type { PendingAttachment, SessionMode, TokenEditorHandle, WSStatus } from "../../shared/actionBarTypes";
import { type MessageKey } from "../../i18n";
import { type SendShortcut } from "../../services/prefs/sendShortcut";
import { type UploadProgress } from "../../services/upload";
import { type Session } from "../../services/session";

export type SessionInfo = {
  key: string;
  /** Project changes go to the bound workspace, never to global agent defaults. */
  projectAgent?: {
    options: import("../../shared/agentTypes").AgentStatus[];
    select: (agent: string, model?: string) => void;
    selectEffort: (effort?: string) => void;
    fastService?: "on" | "off";
    selectFastService: (fast?: "" | "on" | "off") => void;
    disabled: boolean;
    queued?: { label: string; cancel: () => void };
  };
  projectNodeId?: string;
  projectSessionAvailable?: boolean;
  projectCompact?: import("../../services/agent/contextSaving").ProjectCompactView;
  session_key?: string;
  root_id?: string;
  name: string;
  type: "chat" | "plugin" | "command";
  agent: string;
  model?: string;
  shell?: string;
  mode?: string;
  effort?: string;
  fast_service?: string;
  plan_mode?: boolean;
  pending?: boolean;
};

export type AttachedFileContext = {
  filePath: string;
  fileName: string;
  startLine?: number;
  endLine?: number;
  text?: string;
};

export type QueuedMessageInfo = {
  id: string;
  content: string;
  agent?: string;
  created_at?: string;
  steer_token?: string;
  steer_mode?: SteerMode;
  steer_state?: "sending" | "sent" | "unknown" | "record_failed" | "rejected";
};

export type { SessionMode, WSStatus, PendingAttachment, TokenEditorHandle, MessageKey, SendShortcut, UploadProgress };

export type ActionBarProps = {
  status?: WSStatus;
  agentsVersion?: number;
  codexRateLimitsRefreshToken?: number;
  currentRootId?: string | null;
  currentRootNodeId?: string | null;
  currentRootIsGitRepo?: boolean;
  currentSession?: SessionInfo | null;
  pendingPlanMode?: boolean;
  rootColor?: string | null;
  attachedFileContext?: AttachedFileContext | null;
  canOpenSessionDrawer?: boolean;
  /** 看板/工作台不是对话语境：不渲染输入区，移动端只留呼出左右侧栏的按钮。 */
  hideComposer?: boolean;
  sessionDrawerOpen?: boolean;
  detachedBoundSession?: boolean;
  editDraftRequest?: {
    id: number;
    content: string;
  } | null;
  queuedMessages?: QueuedMessageInfo[];
  inputHistory?: string[];
  mobileEnterKeySends?: boolean;
  sendShortcut?: SendShortcut | null;
  onSendMessage?: (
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
  ) => void | Promise<void>;
  onSetPlanMode?: (
    enabled: boolean,
    sessionKey?: string,
    rootId?: string,
  ) => void | Promise<void>;
  onCancelCurrentTurn?: (sessionKey: string) => void;
  onRemoveQueuedMessage?: (queueId: string) => void | Promise<void>;
  onUpdateQueuedMessage?: (queueId: string, content: string) => void | Promise<void>;
  onSteerQueuedMessage?: (queueId: string, token: string) => void | Promise<void>;
  onSendQueuedMessageNow?: (queueId: string) => void | Promise<void>;
  onNewSession?: () => void;
  /** 蓝环上滑拉出的快捷切换面板：切项目 / 切会话。 */
  onSelectProject?: (rootId: string) => void;
  onSelectSession?: (session: Session) => void;
  onRequestFileContext?: () => void;
  onClearFileContext?: () => void;
  onSessionClick?: () => void;
};
