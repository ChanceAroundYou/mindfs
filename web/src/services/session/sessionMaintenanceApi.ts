// 会话维护（会话压缩 skill 的无损部分）的 HTTP 封装。
//
// 这些端点都是数据面请求，跟着会话所属节点走；rootless 诊断（跨项目）用页面当前
// 激活节点。组件不许直接 import 本文件 —— 入口是 useSessionMaintenance。
import { protectedJSON } from "../net/api";
import { appURL } from "../net/base";
import { getRootNodeId } from "../net/rootNode";
import type {
  MaintenanceCleanResult,
  MaintenanceLockResult,
  MaintenanceReport,
  MaintenanceRescuePreview,
  MaintenanceRescueResult,
  MaintenanceRestoreResult,
  RuntimeIssueReport,
  RuntimeSweepReport,
  SessionMaintenanceTarget,
} from "../../shared/sessionMaintenance";

function maintenanceURL(path: string, rootId?: string, nodeId?: string): string {
  const params = new URLSearchParams();
  if (rootId) params.set("root", rootId);
  const targetNode = nodeId || (rootId ? getRootNodeId(rootId) : undefined);
  return appURL(path, params, targetNode);
}

// 诊断会逐行扫描完整转录，清理还要重写文件；跨节点请求的通用 10s deadline 是
// 给「节点是否存活」用的，套在这些用户显式触发的长操作上会误报超时。这里统一
// 放宽到 60s，并让 deadline 仍由 AbortSignal 兜底。
const MAINTENANCE_REQUEST_TIMEOUT_MS = 60_000;

function postJSON<T>(path: string, rootId: string | undefined, body: Record<string, unknown>, nodeId?: string): Promise<T> {
  return protectedJSON<T>(maintenanceURL(path, rootId, nodeId), {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ ...body, root_id: rootId ?? "" }),
    signal: AbortSignal.timeout(MAINTENANCE_REQUEST_TIMEOUT_MS),
  });
}

export function fetchMaintenanceDiagnose(rootId?: string, nodeId?: string): Promise<MaintenanceReport> {
  return protectedJSON<MaintenanceReport>(maintenanceURL("/api/sessions/maintenance/diagnose", rootId, nodeId), {
    signal: AbortSignal.timeout(MAINTENANCE_REQUEST_TIMEOUT_MS),
  });
}

export function cleanMaintenanceLocks(nodeId?: string): Promise<MaintenanceLockResult> {
  return postJSON<MaintenanceLockResult>("/api/sessions/maintenance/locks/clean", undefined, {}, nodeId);
}

export function cleanSessionImages(sessionKey: string, rootId?: string, nodeId?: string): Promise<MaintenanceCleanResult[]> {
  return postJSON<MaintenanceCleanResult[]>(
    `/api/sessions/${encodeURIComponent(sessionKey)}/maintenance/images/clean`,
    rootId,
    {},
    nodeId,
  );
}

/** 删空会话是破坏性动作：服务端只在 confirm 为真时执行，非空会话会返回可读错误。 */
export function purgeEmptySession(sessionKey: string, rootId?: string, nodeId?: string): Promise<MaintenanceCleanResult[]> {
  return postJSON<MaintenanceCleanResult[]>(
    `/api/sessions/${encodeURIComponent(sessionKey)}/maintenance/purge`,
    rootId,
    { confirm: true },
    nodeId,
  );
}

/** 救援预览只读：不改文件，不生成备份，用来先给用户看账。 */
export function previewSessionRescue(
  sessionKey: string,
  rootId?: string,
  nodeId?: string,
): Promise<MaintenanceRescuePreview[]> {
  return postJSON<MaintenanceRescuePreview[]>(
    `/api/sessions/${encodeURIComponent(sessionKey)}/maintenance/rescue/preview`,
    rootId,
    {},
    nodeId,
  );
}

/** 救援必须显式 confirm；服务端会在写入前留 .bak。 */
export function rescueSession(
  sessionKey: string,
  rootId?: string,
  nodeId?: string,
): Promise<MaintenanceRescueResult[]> {
  return postJSON<MaintenanceRescueResult[]>(
    `/api/sessions/${encodeURIComponent(sessionKey)}/maintenance/rescue`,
    rootId,
    { confirm: true },
    nodeId,
  );
}

/** 从最近一份 .bak 还原同样要求 confirm。 */
export function restoreSessionBackup(
  sessionKey: string,
  rootId?: string,
  nodeId?: string,
): Promise<MaintenanceRestoreResult[]> {
  return postJSON<MaintenanceRestoreResult[]>(
    `/api/sessions/${encodeURIComponent(sessionKey)}/maintenance/restore`,
    rootId,
    { confirm: true },
    nodeId,
  );
}

export function fetchRuntimeIssues(rootId: string, nodeId?: string): Promise<RuntimeIssueReport> {
  return protectedJSON<RuntimeIssueReport>(maintenanceURL("/api/sessions/runtime-issues", rootId, nodeId), {
    signal: AbortSignal.timeout(MAINTENANCE_REQUEST_TIMEOUT_MS),
  });
}

export function sweepRuntimeIssues(rootId: string, nodeId?: string): Promise<RuntimeSweepReport> {
  return postJSON<RuntimeSweepReport>("/api/sessions/runtime-issues/sweep", rootId, { apply: true }, nodeId);
}

/**
 * 换目录能力。后端现在没有单独的 capability 端点：有 root 且会话空闲才显示入口，
 * 其它 harness（codex 等）与不支持的会话由服务端返回可读错误，前端不提前拦截、
 * 也不再写死 agent === "claude"。
 */
export function canRepointSession(target: Pick<SessionMaintenanceTarget, "rootId" | "running"> | null): boolean {
  return !!target?.rootId && !target.running;
}
