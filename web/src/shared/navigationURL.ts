export type MainViewMode = "workspace" | "board" | "files" | "chat";
export const MAIN_VIEW_MODES: MainViewMode[] = ["workspace", "board", "files", "chat"];

export type URLState = {
  root: string;
  node?: string;
  file: string;
  session: string;
  cursor: number;
  pluginQuery: Record<string, string>;
  // 主面板模式也进 URL：按钮高亮与面板显示必须同源恢复（缺省时回落 localStorage）。
  view?: MainViewMode;
  task?: string;
  taskRoot?: string;
  taskNode?: string;
  router?: "board" | "chat" | "split";
};

export function parsePluginQuery(search: string): Record<string, string> {
  const params = new URLSearchParams(search);
  const query: Record<string, string> = {};
  params.forEach((value, key) => {
    if (key.startsWith("vp_")) {
      query[key.slice("vp_".length)] = value;
    }
  });
  return query;
}

export function parseCursor(value: string | null): number {
  if (!value) return 0;
  const parsed = Number.parseInt(value, 10);
  if (!Number.isFinite(parsed) || parsed < 0) return 0;
  return parsed;
}

// Android task completion receipts share the session notification transport.
// Older clients also persisted the receipt key in the session query parameter.
export function notificationTaskId(key: string): string | undefined {
  return key.startsWith("task:") ? key.slice(5).trim() : undefined;
}

export function readURLState(): URLState {
  const params = new URLSearchParams(window.location.search);
  const session = params.get("session") || "";
  const legacyTask = notificationTaskId(session);
  const view = legacyTask !== undefined ? "board" : params.get("view");
  return {
    root: params.get("root") || "",
    node: params.get("node") || "",
    file: params.get("file") || "",
    session: legacyTask === undefined ? session : "",
    cursor: parseCursor(params.get("cursor")),
    pluginQuery: parsePluginQuery(window.location.search),
    task: params.get("task") || legacyTask || "",
    taskRoot: params.get("taskRoot") || (legacyTask && params.get("root")) || "",
    taskNode: params.get("taskNode") || (legacyTask && params.get("node")) || "",
    router: (["board", "chat", "split"].includes(params.get("router") || "") ? params.get("router") : undefined) as URLState["router"],
    view: MAIN_VIEW_MODES.includes(view as MainViewMode)
      ? (view as MainViewMode)
      : undefined,
  };
}

export function buildURLSearch(next: URLState): string {
  const params = new URLSearchParams();
  if (next.root) params.set("root", next.root);
  if (next.node) params.set("node", next.node);
  if (next.file) params.set("file", next.file);
  if (next.session) params.set("session", next.session);
  if (next.cursor > 0) params.set("cursor", String(next.cursor));
  if (next.view) params.set("view", next.view);
  if (next.task) params.set("task", next.task);
  if (next.taskRoot) params.set("taskRoot", next.taskRoot);
  if (next.taskNode) params.set("taskNode", next.taskNode);
  if (next.router) params.set("router", next.router);
  Object.entries(next.pluginQuery).forEach(([key, value]) => {
    if (!key) return;
    params.set(`vp_${key}`, String(value));
  });
  const encoded = params.toString();
  return encoded ? `?${encoded}` : "";
}
