import { appURL } from "../net/base";
import { protectedJSON } from "../net/api";
import type { RouterTranscript, TaskMessage } from "../../shared/taskMessages";

// 任务留言队列与 Router 会话转录的数据层（S9 / 计划 §7）。
//
// 旧 `/activities` 系列已整体退役：发送留言走 `/messages`，历史对话走
// `/router-session/transcript`，提问/审批统一走 pending_asks（见 pendingAsk.ts）。

export type TaskMessageCreateInput = {
  body: string;
  workflowChoice?: string;
  workflowVersionId?: string;
  agent?: string;
  model?: string;
  effort?: string;
  fastService?: "" | "on" | "off";
  agentMode?: string;
  /** 客户端幂等键；缺省时后端按内容去重。 */
  clientMessageId?: string;
};

export type TaskMessageCreateResult = {
  message: TaskMessage;
  /** true = 已排队等待 Router；false = 已直接派发。 */
  queued: boolean;
};

function requiredRoot(rootId: string): string {
  const root = String(rootId || "").trim();
  if (!root) throw new Error("root_id required");
  return root;
}

/** 待消费/排队的任务留言（取消前的可见集合）。 */
export async function listTaskMessages(
  taskId: string,
  rootId: string,
  nodeId?: string,
): Promise<TaskMessage[]> {
  const params = new URLSearchParams({ root_id: requiredRoot(rootId) });
  const payload = await protectedJSON<{ messages?: TaskMessage[] }>(
    appURL(`/api/tasks/${encodeURIComponent(taskId)}/messages`, params, nodeId),
  );
  return Array.isArray(payload?.messages) ? payload.messages : [];
}

export async function createTaskMessage(
  taskId: string,
  rootId: string,
  input: TaskMessageCreateInput,
  nodeId?: string,
): Promise<TaskMessageCreateResult> {
  const body: Record<string, unknown> = {
    root_id: requiredRoot(rootId),
    body: String(input.body || "").trim(),
  };
  if (input.workflowChoice) body.workflow_choice = input.workflowChoice;
  if (input.workflowVersionId) body.workflow_version_id = input.workflowVersionId;
  if (input.agent) body.agent = input.agent;
  if (input.model) body.model = input.model;
  if (input.effort) body.effort = input.effort;
  if (input.fastService) body.fast_service = input.fastService;
  if (input.agentMode) body.agent_mode = input.agentMode;
  if (input.clientMessageId) body.client_message_id = input.clientMessageId;
  const payload = await protectedJSON<{ message?: TaskMessage; queued?: boolean }>(
    appURL(`/api/tasks/${encodeURIComponent(taskId)}/messages`, undefined, nodeId),
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    },
  );
  if (!payload?.message) throw new Error("task message create returned no message");
  return { message: payload.message, queued: payload.queued !== false };
}

/** 取消一条未消费的排队留言；已消费/已终态由后端拒绝（409/404）。 */
export async function cancelTaskMessage(
  taskId: string,
  rootId: string,
  messageId: string,
  nodeId?: string,
): Promise<void> {
  const params = new URLSearchParams({ root_id: requiredRoot(rootId) });
  await protectedJSON(
    appURL(
      `/api/tasks/${encodeURIComponent(taskId)}/messages/${encodeURIComponent(messageId)}`,
      params,
      nodeId,
    ),
    { method: "DELETE" },
  );
}

export type RouterTranscriptOptions = {
  /** 只取 seq 小于该值的更早历史；0/缺省 = 最新窗口。 */
  beforeSeq?: number;
  limit?: number;
};

/** 任务 Router 会话的用户可见转录（后端已滤掉内部 Brief/系统提示）。 */
export async function fetchTaskRouterTranscript(
  taskId: string,
  rootId: string,
  options: RouterTranscriptOptions = {},
  nodeId?: string,
): Promise<RouterTranscript> {
  const params = new URLSearchParams({ root_id: requiredRoot(rootId) });
  if (options.beforeSeq && options.beforeSeq > 0) {
    params.set("before_seq", String(options.beforeSeq));
  }
  if (options.limit && options.limit > 0) params.set("limit", String(options.limit));
  const payload = await protectedJSON<Partial<RouterTranscript>>(
    appURL(`/api/tasks/${encodeURIComponent(taskId)}/router-session/transcript`, params, nodeId),
  );
  return {
    session_key: typeof payload?.session_key === "string" ? payload.session_key : "",
    model: typeof payload?.model === "string" ? payload.model : "",
    status: typeof payload?.status === "string" ? payload.status : "",
    turns: Array.isArray(payload?.turns) ? payload.turns : [],
  };
}