/**
 * 节点角色归一。
 *
 * 后端 `/health` 与 `/api/node-info` 已统一输出 `controller` / `worker` / `edge`；
 * 旧主控仍可能报 legacy `control`（等价 controller）。空值与未知值一律归为空串，
 * 表示「角色未确认」，调用方据此跳过角色相关分支，而不是把它当成某一种角色。
 */
export type NormalizedNodeRole = "controller" | "worker" | "edge" | "";

export function normalizeNodeRole(raw?: string): NormalizedNodeRole {
  const role = String(raw ?? "").trim().toLowerCase();
  if (role === "controller" || role === "control") return "controller";
  if (role === "worker") return "worker";
  if (role === "edge") return "edge";
  return "";
}

/** worker 按配置不提供前端（`GET /` 返回 403）：只有 worker 要隐藏前端入口。 */
export function isWorkerNodeRole(role: NormalizedNodeRole): boolean {
  return role === "worker";
}