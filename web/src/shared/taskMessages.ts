// 任务留言队列与 Router 会话转录的共享类型与纯逻辑（components 与 hooks 共用）。
//
// 为什么单独放 shared：仓库规则禁止 components 直接 import services
// （web/tests/reviewer-architecture-rules.test.mjs 钉住）。类型与纯函数放这里，
// 带副作用的取数留在 services/task/taskMessages.ts。
//
// 后端契约（计划 §7 / §16.4，S9）：
//   POST   /api/tasks/{id}/messages   { root_id, body, workflow_choice?, ... } → { message, queued }
//   GET    /api/tasks/{id}/messages?root_id=                                    → { messages }（待消费/排队）
//   DELETE /api/tasks/{id}/messages/{messageId}                                 → 取消未消费消息
//   GET    /api/tasks/{id}/router-session/transcript?root_id=&before_seq=&limit= → { session_key, model, status, turns }

/** 留言的投递目标：router（任务对话默认）或某个 node。 */
export type TaskMessageTargetKind = "router" | "node";

/** 排队中的任务留言。state 取值由后端决定，前端原样保留、只用于展示。 */
export type TaskMessage = {
  id: string;
  task_id: string;
  root_id: string;
  body: string;
  /** queued / running / delivered / failed …；后端真值，前端不发明状态机。 */
  state: string;
  target_kind?: TaskMessageTargetKind;
  agent?: string;
  model?: string;
  workflow_choice?: string;
  workflow_version_id?: string;
  created_at?: string;
};

/** Router 会话转录的一条 turn（后端已过滤内部 Brief/系统提示）。 */
export type RouterTranscriptTurn = {
  seq: number;
  role: string;
  agent?: string;
  model?: string;
  timestamp?: string;
  text?: string;
};

export type RouterTranscript = {
  session_key?: string;
  model?: string;
  status?: string;
  turns: RouterTranscriptTurn[];
};

/** 用户可见的转录行：只有 user / assistant 文本，其余角色不渲染。 */
export type TranscriptTurn = {
  seq: number;
  kind: "user" | "assistant";
  agent?: string;
  model?: string;
  timestamp?: string;
  text: string;
};

/**
 * 转录 → 用户可见行。
 *
 * 后端承诺不把内部 Brief/系统提示作为用户可见内容下发；这里仍按角色再过滤一层
 * （system / internal / tool 之类一律丢弃），空文本行也不渲染 —— 对话流只画
 * 「用户说了什么 / Router 答了什么」。
 */
export function visibleTranscriptTurns(
  turns: RouterTranscriptTurn[] | undefined,
): TranscriptTurn[] {
  if (!Array.isArray(turns)) return [];
  const out: TranscriptTurn[] = [];
  for (const turn of turns) {
    const role = String(turn?.role || "").trim().toLowerCase();
    if (role !== "user" && role !== "assistant") continue;
    const text = String(turn?.text || "");
    if (!text.trim()) continue;
    out.push({
      seq: Number(turn?.seq) || 0,
      kind: role === "user" ? "user" : "assistant",
      agent: turn?.agent ? String(turn.agent) : "",
      model: turn?.model ? String(turn.model) : "",
      timestamp: turn?.timestamp ? String(turn.timestamp) : "",
      text,
    });
  }
  // seq 升序 = 对话时间序；后端已按序返回，这里只是防御乱序窗口。
  return out.sort((a, b) => a.seq - b.seq);
}

/** 留言按创建时间升序（队列顺序）；缺时间的保持原相对顺序。 */
export function orderedTaskMessages(messages: TaskMessage[] | undefined): TaskMessage[] {
  if (!Array.isArray(messages)) return [];
  return [...messages].sort((a, b) => {
    const at = Date.parse(String(a?.created_at || ""));
    const bt = Date.parse(String(b?.created_at || ""));
    if (!Number.isFinite(at) || !Number.isFinite(bt)) return 0;
    return at - bt;
  });
}

/** 发送守卫：空正文且无附件、指定了 workflow 却没选版本、正在发送时都不能发。 */
export function canSendTaskMessage(input: {
  body: string;
  workflowChoice?: string;
  workflowVersionId?: string;
  sending?: boolean;
  hasAttachments?: boolean;
}): boolean {
  if (input.sending) return false;
  if (!String(input.body || "").trim() && !input.hasAttachments) return false;
  if (input.workflowChoice === "specified" && !String(input.workflowVersionId || "").trim()) {
    return false;
  }
  return true;
}