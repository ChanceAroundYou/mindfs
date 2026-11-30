import { appPath, appendQuery } from "./net/base";
import { controlPath } from "./net/controlPlane";
import { getRootNodeId } from "./net/rootNode";
import { protectedJSON } from "./net/api";

import type { ScheduledAgentTask } from "../shared/scheduledTaskTypes";
export type { ScheduledAgentTask } from "../shared/scheduledTaskTypes";

export type ScheduledAgentTaskInput = {
  root_id: string;
  name?: string;
  enabled: boolean;
  task_cron: string;
  agent: string;
  model?: string;
  mode?: string;
  effort?: string;
  fast_service?: "" | "on" | "off";
  workflow_id: string;
  workflow_version_id: string;
  prompt: string;
  new_session_cron?: string;
};

/** Exact shape returned by the existing control-plane /api/workflows/published endpoint. */
export type PublishedWorkflowVersion = {
  workflow_id: string;
  version: string;
  revision?: string;
  published_at?: string;
};

export async function fetchPublishedWorkflowVersions(): Promise<PublishedWorkflowVersion[]> {
  const data = await protectedJSON<{ items?: PublishedWorkflowVersion[] }>(controlPath("/api/workflows/published"));
  if (!Array.isArray(data?.items)) return [];
  return data.items.filter((item) => typeof item?.workflow_id === "string" && typeof item?.version === "string");
}

function taskURL(rootId: string, nodeId?: string): string {
  const params = new URLSearchParams({ root: rootId });
  return appendQuery(appPath("/api/scheduled-agent-tasks", nodeId), params);
}

function taskItemURL(rootId: string, id: string, suffix = "", nodeId?: string): string {
  const params = new URLSearchParams({ root: rootId });
  return `${appPath(`/api/scheduled-agent-tasks/${encodeURIComponent(id)}${suffix}`, nodeId)}?${params.toString()}`;
}

export async function fetchScheduledAgentTasks(rootId: string, nodeId?: string): Promise<ScheduledAgentTask[]> {
  nodeId = nodeId || getRootNodeId(rootId);
  const data = await protectedJSON<{ tasks?: ScheduledAgentTask[] }>(taskURL(rootId, nodeId));
  return Array.isArray(data.tasks) ? data.tasks : [];
}

export async function createScheduledAgentTask(input: ScheduledAgentTaskInput, nodeId?: string): Promise<ScheduledAgentTask> {
  nodeId = nodeId || getRootNodeId(input.root_id);
  const data = await protectedJSON<{ task: ScheduledAgentTask }>(appPath("/api/scheduled-agent-tasks", nodeId), {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(input),
  });
  return data.task;
}

export async function updateScheduledAgentTask(
  id: string,
  input: ScheduledAgentTaskInput,
  nodeId?: string,
): Promise<ScheduledAgentTask> {
  nodeId = nodeId || getRootNodeId(input.root_id);
  const data = await protectedJSON<{ task: ScheduledAgentTask }>(
    appPath(`/api/scheduled-agent-tasks/${encodeURIComponent(id)}`, nodeId),
    {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(input),
    },
  );
  return data.task;
}

export async function deleteScheduledAgentTask(rootId: string, id: string, nodeId?: string): Promise<void> {
  nodeId = nodeId || getRootNodeId(rootId);
  await protectedJSON<{ ok: boolean }>(taskItemURL(rootId, id, "", nodeId), { method: "DELETE" });
}

export async function runScheduledAgentTask(rootId: string, id: string, nodeId?: string): Promise<ScheduledAgentTask> {
  nodeId = nodeId || getRootNodeId(rootId);
  const data = await protectedJSON<{ task: ScheduledAgentTask }>(taskItemURL(rootId, id, "/run", nodeId), {
    method: "POST",
  });
  return data.task;
}
