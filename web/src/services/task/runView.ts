import { appURL } from "../net/base";
import { fetchSessionWindow } from "../session/sessionWindowFetch";
import type { Session } from "../../shared/sessionTypes";
import { APIError, protectedJSON } from "../net/api";
import type {
  NodeRunPayload,
  TaskExecutionEngine,
  WorkflowChoice,
  WorkflowNodeSessionOperation,
  WorkflowRunNodeRuns,
  WorkflowRunPayload,
} from "../../shared/taskComments";
import type { WorkflowGraph } from "../../shared/workflowModel";

export type { NodeRunPayload, TaskExecutionEngine, WorkflowChoice, WorkflowRunNodeRuns, WorkflowRunPayload };

export async function fetchTaskEngine(rootId: string, taskId: string, nodeId?: string): Promise<TaskExecutionEngine> {
  const params = new URLSearchParams({ root_id: rootId });
  const payload = await protectedJSON<{ engine?: TaskExecutionEngine }>(
    appURL(`/api/tasks/${encodeURIComponent(taskId)}/engine`, params, nodeId),
  );
  if (!payload?.engine) throw new Error("Missing task execution engine");
  return payload.engine;
}

export async function fetchWorkflowRun(rootId: string, taskId: string, nodeId?: string): Promise<WorkflowRunPayload> {
  const params = new URLSearchParams({ root_id: rootId });
  const payload = await protectedJSON<{ run?: WorkflowRunPayload }>(
    appURL(`/api/tasks/${encodeURIComponent(taskId)}/runflow`, params, nodeId),
  );
  if (!payload?.run) throw new Error("workflow run not found");
  return payload.run;
}

export type WorkflowNodeRunsResult = {
  /** 平铺的全部节点执行行（旧形状，仍可用于「最近一次有会话的节点」这类挑选）。 */
  nodeRuns: NodeRunPayload[];
  /** 按 Run 分组的历史轮次（旧的在前）。 */
  runs: WorkflowRunNodeRuns[];
};

export async function fetchWorkflowNodeRuns(rootId: string, taskId: string, nodeId?: string): Promise<WorkflowNodeRunsResult> {
  const params = new URLSearchParams({ root_id: rootId });
  // 后端键 runflow_nodes（旧键 node_runs 已退役，见 http_workflow_node_runs.go 改名）。
  const payload = await protectedJSON<{ runflow_nodes?: NodeRunPayload[]; runs?: WorkflowRunNodeRuns[] }>(
    appURL(`/api/tasks/${encodeURIComponent(taskId)}/runflow/nodes`, params, nodeId),
  );
  if (!Array.isArray(payload?.runs)) throw new Error("Missing runflow history");
  return {
    nodeRuns: Array.isArray(payload?.runflow_nodes) ? payload.runflow_nodes : [],
    runs: payload.runs,
  };
}

// The marker prevents an older server that ignores the filter from being
// mistaken for a scoped response. Full history remains available on expansion.
export async function fetchCurrentWorkflowNodeRuns(rootId: string, taskId: string, runId: string, nodeId?: string): Promise<WorkflowRunNodeRuns[]> {
  const params = new URLSearchParams({ root_id: rootId, current_run_id: runId });
  const payload = await protectedJSON<{ current_only?: boolean; runs?: WorkflowRunNodeRuns[] }>(
    appURL(`/api/tasks/${encodeURIComponent(taskId)}/runflow/nodes`, params, nodeId),
  );
  if (payload?.current_only !== true || !Array.isArray(payload.runs) || payload.runs.length !== 1 || payload.runs[0]?.id !== runId || payload.runs[0]?.task_id !== taskId) {
    throw new Error("Current run snapshot unavailable");
  }
  return payload.runs;
}

/**
 * PUT /api/tasks/{id}/runflow 的 409：本地 revision 落后，或编辑触碰了冻结节点。
 * current_revision 由服务端在冲突体里带上（后端并行改动）；缺失时调用方回退到重新拉取。
 */
export class WorkflowRunEditConflictError extends Error {
  currentRevision?: number;
  constructor(message: string, currentRevision?: number) {
    super(message);
    this.name = "WorkflowRunEditConflictError";
    this.currentRevision = currentRevision;
  }
}

/** 冲突体里的 current_revision（数字或数字字符串）；缺失或非法时 undefined。 */
export function workflowRunEditConflictRevision(error: unknown): number | undefined {
  const payload = (error as { payload?: { current_revision?: unknown } })?.payload;
  const revision = payload?.current_revision;
  if (typeof revision === "number" && Number.isFinite(revision)) return revision;
  if (typeof revision === "string" && revision.trim() !== "") {
    const parsed = Number(revision);
    if (Number.isFinite(parsed)) return parsed;
  }
  return undefined;
}

/**
 * 以 CAS 保存运行中 workflow 的图快照（run 模式编辑的唯一写路径）。
 * revision 用 GET runflow 拿到的整数 revision；服务端校验 frozen 节点后整体替换。
 */
export async function putWorkflowRunGraph(
  rootId: string,
  taskId: string,
  revision: number,
  graph: WorkflowGraph,
  nodeId?: string,
): Promise<void> {
  const params = new URLSearchParams({ root_id: rootId });
  try {
    await protectedJSON<{ ok?: boolean }>(
      appURL(`/api/tasks/${encodeURIComponent(taskId)}/runflow`, params, nodeId),
      {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ revision, graph }),
      },
    );
  } catch (error) {
    if ((error as { status?: number })?.status === 409) {
      throw new WorkflowRunEditConflictError(
        error instanceof Error ? error.message : "workflow run revision conflict",
        workflowRunEditConflictRevision(error),
      );
    }
    throw error;
  }
}

/**
 * 用户从 Node 详情显式解绑、切换或恢复节点会话。
 * 跨节点请求显式带 nodeId（不传会静默打到激活节点）；运行中的节点由服务端先有界中断。
 */
export async function applyWorkflowNodeSessionOperation(
  rootId: string,
  taskId: string,
  nodeID: string,
  sourceNodeId: string | undefined,
  operation: WorkflowNodeSessionOperation,
  sessionKey?: string,
  reason?: string,
  runId?: string,
): Promise<void> {
  const params = new URLSearchParams({ root_id: rootId });
  await protectedJSON(
    appURL(
      `/api/tasks/${encodeURIComponent(taskId)}/runflow/nodes/${encodeURIComponent(nodeID)}/session`,
      params,
      sourceNodeId,
    ),
    {
      method: "POST",
      body: JSON.stringify({
        operation,
        run_id: runId,
        session_key: sessionKey ?? "",
        reason: reason ?? "",
      }),
    },
  );
}

export async function updateNodeSettings(rootId: string, taskId: string, source: string | undefined,
  run: WorkflowRunPayload, node: string, patch: {prompt: string} | {agent: string; model: string}) {
  await protectedJSON(appURL(
    `/api/tasks/${encodeURIComponent(taskId)}/runflow/nodes/${encodeURIComponent(node)}/settings`,
    new URLSearchParams({root_id: rootId}), source,
  ), {
    method: "PATCH",
    headers: {"Content-Type": "application/json"},
    body: JSON.stringify({run_id: run.id, revision: run.revision, ...patch}),
  });
}

export function sessionTail(session?: Session) {
  for (const entry of [...(session?.exchanges ?? [])].reverse()) {
    if (!["user", "agent", "assistant"].includes(entry.role || "")) continue;
    const blocks = session?.blocks?.[String(entry.seq)];
    const text = blocks?.length ? blocks.filter(b => b.type === "text").map(b => b.text).join(" ") : entry.content;
    if (text?.trim()) return text.trim().replace(/\s+/g, " ").slice(0, 240);
  }
  return "";
}

export async function fetchSessionTail(root: string, key: string, source?: string) {
  const result = await fetchSessionWindow(root, key, { latest: 2, nodeId: source, reuseWithinMs: 3000 });
  const session: Session | undefined = result?.session;
  return { text: sessionTail(session), updated: session?.updated_at, name: session?.name };
}

export async function fetchRunPreviews(root: string, task: string, run: string, source?: string) {
  const response = await protectedJSON<{ previews: Record<string, { name: string; text: string; updated_at: string }> }>(
    appURL(`/api/tasks/${encodeURIComponent(task)}/runflow/session-previews`,
      new URLSearchParams({ root_id: root, run_id: run }), source),
  ).catch(error => {
    // Controllers predating batch previews still expose the run's local bindings.
    if (error instanceof APIError && error.status === 404) return { previews: {} };
    throw error;
  });
  return response?.previews ?? {};
}
