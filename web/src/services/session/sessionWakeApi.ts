import { appURL } from "../net/base";
import { protectedJSON } from "../net/api";
import { getRootNodeId } from "../net/rootNode";

export type SessionWake = {
  id: string;
  due_at: string;
  prompt: string;
  status: "waiting" | "submitted" | "completed" | "failed" | "unknown" | "cancelled";
  error?: string;
};

function wakeURL(root: string, key: string, nodeId?: string, id?: string) {
  const params = new URLSearchParams({ root });
  if (id) params.set("id", id);
  return appURL(`/api/session-wakes/${encodeURIComponent(key)}`, params, nodeId || getRootNodeId(root));
}

export function fetchSessionWake(root: string, key: string, nodeId?: string) {
  return protectedJSON<SessionWake | null>(wakeURL(root, key, nodeId));
}

export function cancelSessionWake(root: string, key: string, id: string, nodeId?: string) {
  return protectedJSON<SessionWake | null>(wakeURL(root, key, nodeId, id), { method: "DELETE" });
}
