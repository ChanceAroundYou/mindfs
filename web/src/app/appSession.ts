/**
 * 会话列表项模型与映射。
 * toSessionItem 是服务端原始会话 → 前端列表项的唯一转换点。
 * 拆自 appSupport.tsx（2026-09 App.tsx 拆分）。
 */
import { normalizeFastService } from "./appTask";
import { mergeSessionItems } from "../services/session/sessionListMerge";
import { sessionKeyNodeId, scopeSessionKey } from "../shared/scope";
import type { SessionPresence } from "../shared/sessionPresence";
import type { ExchangeSender, SessionAuxFlags } from "../shared/sessionTypes";
import {  QueuedUserMessage ,  RelatedFile ,  RelatedWorktree ,  Session ,  TokenUsage  } from "../services/session";

export type SessionMode = "chat" | "plugin" | "command";

export type WSStatus = "connecting" | "connected" | "reconnecting" | "disconnected";

export function isTopLevelSessionItem(session: SessionItem): boolean {
  return !String(session?.parent_session_key || "").trim();
}

export type SessionItem = {
  key: string;
  session_key: string;
  root_id?: string;
  _nodeId?: string;
  name?: string;
  type?: SessionMode;
  parent_session_key?: string;
  parent_tool_call_id?: string;
  agent?: string;
  model?: string;
  shell?: string;
  source?: string;
  task_id?: string;
  mode?: string;
  effort?: string;
  fast_service?: "" | "on" | "off";
  plan_mode?: boolean;
  scope?: string;
  purpose?: string;
  created_at?: string;
  updated_at?: string;
  pinned_at?: string | null;
  archived_at?: string | null;
  closed_at?: string;
  /** 有个 ask_user 提问还没回答（服务端下发，喂空心灯 — 见 shared/sessionPresence.ts） */
  awaiting_answer?: boolean;
  title?: string;
  agent_session_id?: string;
  context_window?: {
    totalTokens: number;
    modelContextWindow: number;
  };
  search_seq?: number;
  search_target_id?: string;
  search_snippet?: string;
  search_match_type?: "name" | "user" | "reply";
  related_files?: RelatedFile[];
  related_worktree?: RelatedWorktree | null;
  worktree_missing?: boolean;
  /** 绿色 worktree 标签的判据（派生、后端算）：见 shared/sessionTypes.ts 的同名字段。 */
  worktree_active?: boolean;
  /** 会话的工作目录（cwd），空 = 项目主 checkout。见 shared/sessionTypes.ts 的同名字段。 */
  work_dir?: string;
  // aux_flags 是会话行的内容徽标数据源（G-AD）：toSessionItem 从列表 payload 透传（WS 增量另见 realtimeWsSessionMeta）。
  aux_flags?: SessionAuxFlags;
  exchanges?: Array<{
    seq?: number;
    role?: string;
    agent?: string;
    content?: string;
    thought_id?: string;
    timestamp?: string;
    model?: string;
    model_display_name?: string;
	    mode?: string;
	    effort?: string;
	    fast_service?: "" | "on" | "off";
	    context_window?: {
      totalTokens: number;
      modelContextWindow: number;
    };
    token_usage?: TokenUsage;
    sender?: ExchangeSender | null;
  }>;
  pending?: boolean;
  /** 派生四态（自有 pending / 等回答 / 后代在跑 / 全闲），由列表一次性盖上，见 shared/sessionPresence */
  presence?: SessionPresence;
};

export type MultiProjectSessionGroup = {
  rootId: string;
  rootName: string;
  latestSessionTime: string;
  sessions: SessionItem[];
  totalCount: number;
  _nodeId?: string;
  _nodeColor?: string;
  _nodeName?: string;
  projectRouter?: { sessionKey: string; running?: boolean; awaiting?: boolean; waiting?: boolean };
  /** 该分组所属节点本轮拉取失败：内容是上次成功的旧快照，不是最新（见 App.tsx 合并逻辑） */
  _unreachable?: boolean;
};

export type SlashCommandResult = {
  rootId: string;
  sessionKey: string;
  requestId: string;
  command: string;
  content: string;
  status: "running" | "complete" | "failed";
  error?: string;
  createdAt?: number;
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
};

export function latestExchangeText(
  exchanges: unknown,
  field: "agent" | "mode" | "effort" | "fast_service",
): string {
  if (!Array.isArray(exchanges)) {
    return "";
  }
  for (let i = exchanges.length - 1; i >= 0; i -= 1) {
    const value = (exchanges[i] as Record<string, unknown> | null)?.[field];
    if (typeof value === "string" && value.trim()) {
      return value;
    }
  }
  return "";
}

/** 只替换本轮成功的节点；旧式无节点键继续保留。 */
export function mergeReplyingStateByNode(
  previous: Record<string, boolean>,
  fresh: Record<string, boolean>,
  okNodeIds: Iterable<string>,
): Record<string, boolean> {
  const ok = new Set(Array.from(okNodeIds, (v) => String(v || "").trim()).filter(Boolean));
  const next: Record<string, boolean> = {};
  for (const [key, value] of Object.entries(previous || {})) {
    const nid = sessionKeyNodeId(key);
    if (nid && ok.has(nid)) continue; // 成功节点由新值覆盖
    next[key] = value;
  }
  Object.assign(next, fresh);
  const keys = Object.keys(next);
  return keys.length === Object.keys(previous).length && keys.every((key) => Object.prototype.hasOwnProperty.call(previous, key) && previous[key] === next[key]) ? previous : next;
}

export function applyPendingToMultiProjectGroups(
  groups: MultiProjectSessionGroup[],
  pendingByKey: Record<string, boolean>,
  awaitingByKey?: Record<string, boolean>,
): MultiProjectSessionGroup[] {
  let groupsChanged = false;
  const result = groups.map((group) => {
    let sessionsChanged = false;
    const sessions = group.sessions.map((session) => {
      const key = scopeSessionKey(group._nodeId || "", group.rootId, session.key || session.session_key);
      const next: any = {
        ...(session as any),
        pending: !!pendingByKey[key],
      };
      if (awaitingByKey) {
        const known = Object.prototype.hasOwnProperty.call(awaitingByKey, key);
        const awaiting = known ? awaitingByKey[key] === true : false;
        next.awaiting_answer = awaiting;
        if (known) {
          next.aux_flags = {
            ...normalizeSessionAuxFlags((session as any).aux_flags),
            ask_user_waiting: awaiting,
          };
        }
      }
      const flagsBefore = (session as any).aux_flags;
      const flagsAfter = next.aux_flags;
      const flagsEqual = flagsBefore === flagsAfter || (flagsBefore && flagsAfter &&
        Object.keys(flagsBefore).length === Object.keys(flagsAfter).length &&
        Object.keys(flagsBefore).every((key) => flagsBefore[key] === flagsAfter[key]));
      if ((session as any).pending === next.pending &&
          (session as any).awaiting_answer === next.awaiting_answer && flagsEqual) return session;
      sessionsChanged = true;
      return next as SessionItem;
    }) as SessionItem[];
    if (!sessionsChanged) return group;
    groupsChanged = true;
    return { ...group, sessions: mergeSessionItems(sessions, []) };
  });
  return groupsChanged ? result : groups;
}
export function sessionInputHistory(session: { exchanges?: Array<{ role?: string; content?: string }> } | null | undefined): string[] {
  const exchanges = Array.isArray(session?.exchanges) ? session.exchanges : [];
  const items: string[] = [];
  for (const exchange of exchanges) {
    if (exchange?.role !== "user") {
      continue;
    }
    const content = String(exchange.content || "").trim();
    if (content) {
      items.push(content);
    }
  }
  return items;
}

export function toSessionItem(
  rootID: string | null | undefined,
  session: any,
): SessionItem | null {
  if (!session) {
    return null;
  }
  const key = session?.key || session?.session_key || "";
  const nextRoot =
    (session?.root_id as string | undefined) || String(rootID || "");
  if (!key || !nextRoot) {
    return null;
  }
  return {
    key,
    session_key: key,
    root_id: nextRoot,
    name: typeof session?.name === "string" ? session.name : "",
    type: normalizeMode(session?.type),
    parent_session_key:
      typeof session?.parent_session_key === "string" ? session.parent_session_key : undefined,
    parent_tool_call_id:
      typeof session?.parent_tool_call_id === "string" ? session.parent_tool_call_id : undefined,
    source: typeof session?.source === "string" ? session.source : undefined,
    task_id: typeof session?.task_id === "string" ? session.task_id : undefined,
    // 后端列表查询下发：同一任务的顶层会话数，侧栏分组靠它判「是否真的只有一条」。
    task_session_count: typeof session?.task_session_count === "number" && session.task_session_count > 0 ? session.task_session_count : undefined,
    agent:
      typeof session?.agent === "string" && session.agent.trim()
        ? session.agent
        : latestExchangeText(session?.exchanges, "agent"),
    model: typeof session?.model === "string" ? session.model : "",
    shell: typeof session?.shell === "string" ? session.shell : "",
    mode:
      typeof session?.mode === "string" && session.mode.trim()
        ? session.mode
        : latestExchangeText(session?.exchanges, "mode"),
    effort:
      typeof session?.effort === "string" && session.effort.trim()
        ? session.effort
        : latestExchangeText(session?.exchanges, "effort"),
    fast_service:
      normalizeFastService(session?.fast_service) ||
      normalizeFastService(latestExchangeText(session?.exchanges, "fast_service")),
    plan_mode:
      typeof session?.plan_mode === "boolean"
        ? session.plan_mode
        : false,
    scope: typeof session?.scope === "string" ? session.scope : "",
    purpose: typeof session?.purpose === "string" ? session.purpose : "",
    created_at:
      typeof session?.created_at === "string" ? session.created_at : undefined,
    updated_at:
      typeof session?.updated_at === "string" ? session.updated_at : undefined,
    pinned_at:
      typeof session?.pinned_at === "string" && session.pinned_at
        ? session.pinned_at
        : undefined,
    archived_at:
      typeof session?.archived_at === "string" && session.archived_at
        ? session.archived_at
        : undefined,
    closed_at:
      typeof session?.closed_at === "string" ? session.closed_at : undefined,
    // 「有个 ask_user 提问还没回答」由服务端随列表项下发（sessionListResponse）。
    // 注意它**不**是 pending：pending 表达"在跑"（实心灯），它表达"在等你"（空心灯），
    // 两者互斥。toSessionItem 是白名单构造器，漏了这行字段就被丢掉，灯永远算不出来。
    awaiting_answer: session?.awaiting_answer === true,
    context_window:
      session?.context_window &&
      Number(session.context_window.totalTokens) > 0 &&
      Number(session.context_window.modelContextWindow) > 0
        ? {
            totalTokens: Number(session.context_window.totalTokens),
            modelContextWindow: Number(session.context_window.modelContextWindow),
          }
        : undefined,
    search_seq:
      typeof session?.search_seq === "number" ? session.search_seq : undefined,
    search_target_id:
      typeof session?.search_target_id === "string"
        ? session.search_target_id
        : undefined,
    search_snippet:
      typeof session?.search_snippet === "string"
        ? session.search_snippet
        : undefined,
    search_match_type:
      session?.search_match_type === "name" ||
      session?.search_match_type === "user" ||
      session?.search_match_type === "reply"
        ? session.search_match_type
        : undefined,
    related_files: Array.isArray(session?.related_files)
      ? session.related_files
      : undefined,
    related_worktree:
      session?.related_worktree === null
        ? null
        : session?.related_worktree && typeof session.related_worktree === "object"
          ? session.related_worktree
          : undefined,
    worktree_missing:
      typeof session?.worktree_missing === "boolean" ? session.worktree_missing : undefined,
    worktree_active:
      typeof session?.worktree_active === "boolean" ? session.worktree_active : undefined,
    // 白名单构造器：漏了这行，换过目录的会话在标题栏里就显示不出新目录。
    work_dir: typeof session?.work_dir === "string" ? session.work_dir : undefined,
    aux_flags: normalizeSessionAuxFlags(session?.aux_flags),
    pending: typeof session?.pending === "boolean" ? session.pending : undefined,
    // 多节点同名项目：记录会话归属节点，选择会话时按节点路由
    ...(typeof (session as any)?._nodeId === "string" && (session as any)._nodeId
      ? { _nodeId: (session as any)._nodeId as string }
      : {}),
  } as SessionItem;
}

// normalizeSessionAuxFlags 是 aux_flags 的唯一归一化点（G-AD）：toSessionItem 与
// session.meta.updated 增量合并共用。布尔缺省 false、error 缺省空串；非对象输入
// （历史 payload / 缓存）一律归一成空徽标，不抛错。
export function normalizeSessionAuxFlags(value: unknown): SessionAuxFlags | undefined {
  if (!value || typeof value !== "object") {
    return undefined;
  }
  const raw = value as Record<string, unknown>;
  // G-WTQ：错误字段改名 last_error；历史 payload / 缓存里的 session_error 仍按旧名读。
  const rawError = typeof raw.last_error === "string" ? raw.last_error : raw.session_error;
  const error = typeof rawError === "string" ? rawError.trim() : "";
  const flags: SessionAuxFlags = {
    ask_user_waiting: raw.ask_user_waiting === true,
    has_plan: raw.has_plan === true,
    has_todos: raw.has_todos === true,
    has_task: raw.has_task === true,
    ...(error ? { last_error: error } : {}),
  };
  if (!flags.ask_user_waiting && !flags.has_plan && !flags.has_todos && !flags.has_task && !error) {
    return undefined;
  }
  return flags;
}

export type Exchange = {
  role: string;
  /** MindFS 权威身份（G-BI）：实时缓存与 overlay 按它对账，文本相似不作身份判据 */
  mindfs_id?: string;
  agent?: string;
  model?: string;
  model_display_name?: string;
  mode?: string;
  effort?: string;
  fast_service?: "" | "on" | "off";
  content?: string;
  thought_id?: string;
  context_window?: {
    totalTokens: number;
    modelContextWindow: number;
  };
  token_usage?: TokenUsage;
  timestamp?: string;
  toolCall?: any;
  todoUpdate?: any;
  planUpdate?: any;
  compactNotice?: any;
  request_id?: string;
  pending_ack?: boolean;
};

export type PendingSend = {
  rootId: string;
  mode: SessionMode;
  agent: string;
  model?: string;
  model_display_name?: string;
  agentMode?: string;
  effort?: string;
  fastService?: "" | "on" | "off";
  shell?: string;
  message: string;
  timestamp: string;
  requestId?: string;
  sessionKey?: string;
  previousAgentConfig?: Partial<Pick<SessionItem, "agent" | "model" | "mode" | "effort" | "fast_service" | "shell">>;
  tempKey?: string;
  // 断线自愈（pendingDraftRecovery）重放时要用同一次发送的上下文，否则重放出去的那条
  // 会丢掉选区/插件视图，与首次发送不是同一条消息。
  context?: Record<string, unknown>;
};

export type SessionQueueItem = QueuedUserMessage;

export type ViewerSelection = {
  filePath: string;
  text?: string;
  startLine?: number;
  endLine?: number;
};

export type AttachedFileContext = {
  filePath: string;
  fileName: string;
  startLine?: number;
  endLine?: number;
  text?: string;
};

export type GitFileStat = {
  status: string;
  additions: number;
  deletions: number;
};

export type RelatedFileClickTarget = {
  path: string;
  head?: string;
  repo_path?: string;
  repo_name?: string;
  repo_kind?: string;
};

export function relatedFileSelectionKey(file: RelatedFileClickTarget | null | undefined): string {
  if (!file?.path) return "";
  return [
    file.repo_kind || "",
    file.repo_path || "",
    file.head || "",
    file.path,
  ].join("\0");
}

export function hasSessionExchanges(session: Session | null | undefined): boolean {
  return Array.isArray(session?.exchanges) && session.exchanges.length > 0;
}

export function normalizeMode(mode: SessionMode | undefined): SessionMode {
  if (mode === "plugin") return mode;
  if (mode === "command") return mode;
  return "chat";
}

/**
 * 「没选中任何会话时新建并运行」要不要把新会话选进主区。
 *
 * 主区 chat 态的空面板只看 selectedSession（App.tsx: mainView==="chat" &&
 * !selectedSession 分支渲染 view.chatEmpty），不选它就一直停在
 * 「从右侧会话列表选择一个会话开始对话」——agent 明明在跑，用户看着像什么都没发生。
 *
 * 四个前提缺一不可：
 *   - 主区当前没选中会话：已选中就维持原行为（续聊/排队都走 sendSessionKey 分支）；
 *   - 主区处于 chat 态：文件态下不把人从正在看的文件里拽走，仍走抽屉；
 *   - 抽屉没开：开着说明焦点另有归属（浮动会话框）；
 *   - 乐观会话条目造得出来：toSessionItem 失败就没有可渲染的东西。
 */
export function shouldAutoSelectNewSession(input: {
  selectedSession: unknown;
  mainView: string;
  interactionMode: "main" | "drawer";
  draftItem: unknown;
}): boolean {
  return (
    !input.selectedSession &&
    input.mainView === "chat" &&
    input.interactionMode !== "drawer" &&
    !!input.draftItem
  );
}

/**
 * 新会话是否已经在主区（决定还要不要把抽屉顶开）。
 *
 * 新建会话时 sendSessionKey 还是 undefined，真正的身份是 tempKey（pending-* 乐观键），
 * 刚被选进主区后不能因为 sendSessionKey 为空就判成「不在主区」而把抽屉顶开。
 */
export function isSessionShownInMain(input: {
  selectedKey: string;
  sendSessionKey: string | null | undefined;
  tempKey: string;
  interactionMode: "main" | "drawer";
}): boolean {
  if (input.interactionMode === "drawer") return false;
  if (!input.selectedKey) return false;
  if (input.sendSessionKey && input.selectedKey === input.sendSessionKey) {
    return true;
  }
  return !!input.tempKey && input.selectedKey === input.tempKey;
}
