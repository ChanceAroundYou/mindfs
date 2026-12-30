import type React from "react";
import type { AgentStatus } from "../../services/agents";
import type { ExchangeAux, RelatedFile, SessionBlock, TokenUsage } from "../../services/session";
import type { SessionAuxFlags } from "../../shared/sessionTypes";

export type SessionItem = {
  key?: string;
  session_key?: string;
  type?: string;
  name?: string;
  agent?: string;
  // 运行中的实时模型信息（useSessionStreamRuntimeMeta 会写进会话缓存）。状态条用。
  model?: string;
  model_display_name?: string;
  effort?: string;
  fast_service?: string;
  context_window?: {
    totalTokens: number;
    modelContextWindow: number;
  };
  search_seq?: number;
  scope?: string;
  purpose?: string;
  updated_at?: string;
  exchanges?: Array<{
    seq?: number;
    role?: string;
    agent?: string;
    model?: string;
    model_display_name?: string;
    effort?: string;
    fast_service?: string;
    content?: string;
    timestamp?: string;
    context_window?: {
      totalTokens: number;
      modelContextWindow: number;
    };
    token_usage?: TokenUsage;
  }>;
  closed_at?: string;
  source?: string;
  related_files?: RelatedFile[];
  /** 会话行内容徽标（与列表同源）；提问卡活跃态也读它。 */
  aux_flags?: SessionAuxFlags;
  /** 工作目录（cwd），空 = 项目主 checkout。标题栏菜单的「修改目录」行读它。 */
  work_dir?: string;
  /** 会话归属节点，跨节点会话的目录浏览要按它路由。 */
  _nodeId?: string;
  exchange_aux?: Record<string, ExchangeAux[]>;
  // 正文块（CUSTOM(G-BH)，方案 §7）：与 exchange_aux 同形、同生命周期。
  blocks?: Record<string, SessionBlock[]>;
};

export type ExchangeArray = NonNullable<SessionItem["exchanges"]>;

export type SessionViewerProps = {
  session: SessionItem | null;
  /** Caller owns the exchanges and pagination. Never open a managed session for this view. */
  externalHistory?: {
    before: React.ReactNode;
    readingKey?: string;
    olderCursor?: string;
    loadOlder?: () => Promise<unknown>;
    visible?: boolean;
    status?: import("../../shared/sessionStatus").SessionStatusExchange;
    activity?: import("../../shared/sessionActivity").SessionActivity;
    backgroundActive?: boolean;
    sending?: boolean;
    inputLabel?: string;
    statusNotice?: string;
  };
  /** 委托态：自己闲、后代在跑 → 空心「子代理运行中」（列表/头部/底部三处一致） */
  presence?: "running" | "awaiting" | "delegating" | "idle";
  loading?: boolean;
  slashCommandResult?: {
    sessionKey?: string;
    command: string;
    content: string;
    status: "running" | "complete" | "failed";
    error?: string;
    loginNotice?: {
      status?: string;
      loginId?: string;
      verificationUrl?: string;
      userCode?: string;
      error?: string;
      authMode?: string;
      planType?: string;
      inputRequired?: boolean;
    };
  } | null;
  rootId?: string | null;
  rootDisplayName?: string | null;
  rootPath?: string | null;
  rootColor?: string | null;
  interactionMode?: "main" | "drawer";
  targetSeq?: number;
  gitFileStatsByPath?: Record<
    string,
    { status: string; additions: number; deletions: number }
  >;
  onFileClick?: (file: RelatedFile & { name?: string }) => void;
  onRootClick?: (rootId: string) => void;
  onRemoveRelatedFile?: (path: string, head?: string, repoPath?: string, repoKind?: string) => void;
  onAskUserAnswer?: (input: {
    rootId: string;
    sessionKey: string;
    agent?: string;
    toolUseId: string;
    answers: Record<string, string>;
  }) => void | Promise<void>;
  onEditUserMessage?: (content: string) => void;
  onForkAgentMessage?: (seq: number) => void | Promise<void>;
  targetSeqRequestKey?: string | number;
  agents?: AgentStatus[];
  composerOverlayInset?: number;
  scrollContainerRef?: React.RefObject<HTMLDivElement | null>;
  /**
   * 标题栏 ⋯ 菜单的全部 props（含 rename/archive/delete/repoint 回调与路径信息）。
   * 由 useAppSessionView 组装 —— 那里才拿得到会话快照与 app 层 handler。
   * null = 不渲染菜单（drawer 形态的 header 本就不渲染）。
   */
  headerMenu?: Record<string, unknown> | null;
  headerWorktree?: Record<string, unknown> | null;
};

export type AskUserQuestionOption = {
  label?: string;
  description?: string;
};

export type AskUserQuestionItem = {
  question?: string;
  header?: string;
  options?: AskUserQuestionOption[];
  multiSelect?: boolean;
};

export type UploadAttachment = {
  path: string;
  name: string;
  isImage: boolean;
};
