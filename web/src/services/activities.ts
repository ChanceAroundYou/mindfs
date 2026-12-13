// 对话式任务活动流的数据层。
//
// 后端契约（server/internal/api/http_activities.go）：
//   GET  /api/tasks/{id}/activities?root_id=...
//   POST /api/tasks/{id}/activities   { root_id, body, workflow_choice, workflow_version_id?, agent?, model? }
//
// agent/model 是这一轮显式选择；缺省时服务端沿用主会话 / Router 既有配置。
//
// root_id 是必需参数：活动库按项目（root）分片，缺了后端直接 400。这里提前拦住，
// 让调用方拿到明确错误，而不是把空 root 发出去再解析 400。
import { appURL } from "./net/base";
import { protectedJSON } from "./net/api";
import type { TaskActivity, WorkflowChoice } from "../shared/taskComments";

export type { ActivityStatus, TaskActivity, WorkflowChoice } from "../shared/taskComments";

export type CreateActivityRequest = {
  body: string;
  workflow_choice: WorkflowChoice;
  workflow_version_id?: string;
  /** 本轮显式选择的 Agent；缺省沿用主会话 Agent。 */
  agent?: string;
  /** 本轮显式选择的模型；缺省沿用 Agent / Router 默认。 */
  model?: string;
  /** 本轮显式选择的推理档位；缺省沿用 Agent 默认。 */
  effort?: string;
  /** 本轮显式选择的快速服务开关；缺省沿用 Agent 默认。 */
  fast_service?: "" | "on" | "off";
  /** 本轮显式选择的 Agent 模式；缺省沿用 Agent 默认。 */
  agent_mode?: string;
};

export type CreateActivityResponse = {
  user_activity: TaskActivity;
  agent_activity?: TaskActivity | null;
};

function requiredRoot(rootId: string): string {
  const root = String(rootId || "").trim();
  if (!root) throw new Error("root_id required");
  return root;
}

export async function listActivities(
  taskId: string,
  rootId: string,
  nodeId?: string,
): Promise<TaskActivity[]> {
  const params = new URLSearchParams({ root_id: requiredRoot(rootId) });
  const payload = await protectedJSON<{ activities?: TaskActivity[] }>(
    appURL(`/api/tasks/${encodeURIComponent(taskId)}/activities`, params, nodeId),
  );
  return Array.isArray(payload?.activities) ? payload.activities : [];
}

export type AnswerQuestionResponse = {
  user_activity: TaskActivity;
  agent_activity?: TaskActivity | null;
};

export async function createActivity(
  taskId: string,
  rootId: string,
  req: CreateActivityRequest,
  nodeId?: string,
): Promise<CreateActivityResponse> {
  const body: Record<string, unknown> = {
    root_id: requiredRoot(rootId),
    body: req.body,
    workflow_choice: req.workflow_choice,
  };
  // 只在指定 workflow 时带版本，避免空串被后端当成「指定了但版本为空」。
  const versionId = String(req.workflow_version_id || "").trim();
  if (req.workflow_choice === "specified" && versionId) {
    body.workflow_version_id = versionId;
  }
  const agent = String(req.agent || "").trim();
  if (agent) body.agent = agent;
  const model = String(req.model || "").trim();
  if (model) body.model = model;
  const effort = String(req.effort || "").trim();
  if (effort) body.effort = effort;
  const fastService = String(req.fast_service || "").trim();
  if (fastService) body.fast_service = fastService;
  const agentMode = String(req.agent_mode || "").trim();
  if (agentMode) body.agent_mode = agentMode;
  return protectedJSON<CreateActivityResponse>(
    appURL(`/api/tasks/${encodeURIComponent(taskId)}/activities`, undefined, nodeId),
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    },
  );
}

/**
 * 回答 Router 发起的任务提问卡。
 *
 * 与 createActivity 的差别只在入口：答案以「这张卡」为 reply_to 落成一条用户
 * 留言，后端同时把卡收口。会话里的提问卡不走这里 —— 它们的答案必须回到那个
 * 会话的 tool call（WS 的 answerQuestion）。
 */
export async function answerTaskQuestion(
  taskId: string,
  rootId: string,
  activityId: string,
  answers: Record<string, string>,
  nodeId?: string,
): Promise<AnswerQuestionResponse> {
  return protectedJSON<AnswerQuestionResponse>(
    appURL(
      `/api/tasks/${encodeURIComponent(taskId)}/activities/${encodeURIComponent(activityId)}/answer`,
      undefined,
      nodeId,
    ),
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ root_id: requiredRoot(rootId), answers }),
    },
  );
}
