// 会话维护的词汇与状态判断。
//
// 放在 shared 的理由和 syncConflicts.ts 相同：视图不能 import services，而「当前会话
// 是什么状态」「清理前后怎么算」「事件从哪来」既是渲染依据、也是用例钉的对象，必须
// 是纯函数。维护/体检只处理当前会话，所以这里没有跨会话合并、排序或筛选。
import type { MessageKey } from "../i18n";

/** 与后端 sessionmaintenance.SessionReport 一一对应。 */
export type MaintenanceEntry = {
  session_key: string;
  agent: string;
  agent_session_id?: string;
  path?: string;
  bytes: number;
  lines: number;
  image_bytes: number;
  image_blocks?: number;
  attachment_bytes?: number;
  attachment_items?: number;
  runtime_path?: string;
  runtime_missing: boolean;
  root_id?: string;
  project_name?: string;
  session_name?: string;
  /** 转录文件 mtime（Unix 毫秒）；不支持的 harness 没有可信读数。 */
  modified_at?: number;
  unsupported?: string;
  error?: string;
};

export type MaintenanceReport = {
  sessions: MaintenanceEntry[];
  stale_locks?: string[];
  scanned: number;
};

export type MaintenanceCleanResult = {
  path: string;
  removed_images?: number;
  reclaimed_bytes?: number;
  backup_path?: string;
  purged?: boolean;
};

/** 与后端 sessionmaintenance.RescuePreview 一一对应。 */
export type MaintenanceRescuePreview = {
  path: string;
  images?: number;
  image_bytes?: number;
  attachments?: number;
  attachment_bytes?: number;
  reclaimed_bytes?: number;
  backup_path?: string;
};

/** 与后端 sessionmaintenance.RescueResult 一一对应。 */
export type MaintenanceRescueResult = MaintenanceRescuePreview;

/** 与后端 sessionmaintenance.RestoreResult 一一对应。 */
export type MaintenanceRestoreResult = {
  path: string;
  backup_path: string;
  restored_bytes?: number;
};

export const SESSION_MAINTENANCE_EVENT = "mindfs:session-maintenance";
export const SESSION_HEALTH_EVENT = "mindfs:session-health";

export type SessionMaintenanceTarget = {
  sessionKey: string;
  rootId?: string;
  nodeId?: string;
  agent?: string;
  running?: boolean;
  projectName?: string;
  sessionName?: string;
};

/** 字节只用于展示，单位保持十进制以免把 1000 与 1024 混着读。 */
export function formatMaintenanceBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 0) return "—";
  const units = ["B", "KB", "MB", "GB"];
  let value = bytes;
  let unit = 0;
  while (value >= 1000 && unit < units.length - 1) {
    value /= 1000;
    unit += 1;
  }
  const text = unit === 0 ? String(Math.round(value)) : value >= 100 ? value.toFixed(0) : value.toFixed(1);
  return `${text} ${units[unit]}`;
}

export type MaintenanceCapabilities = {
  cleanImages: boolean;
  purgeEmpty: boolean;
};

/**
 * 服务端没给单会话 capability 端点，这里只按诊断结果判断「有没有可做的事」；
 * 真正能否执行由服务端复核并返回可读错误（例如空会话非空、不支持的 harness）。
 */
export function maintenanceCapabilities(entry: MaintenanceEntry): MaintenanceCapabilities {
  const blocked = !!entry.error || !!entry.unsupported;
  return {
    cleanImages: !blocked && entry.image_bytes > 0,
    // 诊断不带「是否真为空」，按钮常驻但文案写明只删空会话，confirm 由服务端把关。
    purgeEmpty: !blocked,
  };
}

export function shortSessionKey(sessionKey: string): string {
  const tail = sessionKey.split("/").filter(Boolean).pop() ?? sessionKey;
  return tail.length > 24 ? `${tail.slice(0, 24)}…` : tail;
}

const AGENT_DISPLAY_NAMES: Record<string, string> = {
  claude: "Claude",
  codex: "Codex",
  dsh: "DSH",
  opencode: "OpenCode",
  antigravity: "Antigravity",
};

/** 来源只做展示：未知 harness 仍显示原始名，不猜成别的 agent。 */
export function agentDisplayName(agent: string): string {
  const trimmed = agent.trim();
  if (!trimmed) return "—";
  return AGENT_DISPLAY_NAMES[trimmed.toLowerCase()] ?? trimmed;
}

/** 一行一个语义：会话编号、来源、大小、状态各自有标签，不再用 · 串成一坨。 */
export type MaintenanceReading = {
  key: "transcript" | "images" | "attachments";
  label: MessageKey;
  bytes: number;
  value: string;
};

export function maintenanceReadings(entry: MaintenanceEntry): MaintenanceReading[] {
  // 不支持的 harness 没有可信的转录读数；别用 0 B 冒充「已扫描」。
  if (entry.unsupported || entry.error) return [];
  const readings: MaintenanceReading[] = [
    {
      key: "transcript",
      label: "sessionMaintenance.reading.transcript",
      bytes: entry.bytes,
      value: formatMaintenanceBytes(entry.bytes),
    },
  ];
  if (entry.image_bytes > 0) {
    readings.push({
      key: "images",
      label: "sessionMaintenance.reading.images",
      bytes: entry.image_bytes,
      value: formatMaintenanceBytes(entry.image_bytes),
    });
  }
  if ((entry.attachment_bytes ?? 0) > 0) {
    readings.push({
      key: "attachments",
      label: "sessionMaintenance.reading.attachments",
      bytes: entry.attachment_bytes ?? 0,
      value: formatMaintenanceBytes(entry.attachment_bytes ?? 0),
    });
  }
  return readings;
}

export type MaintenanceStatusTone = "bad" | "warn" | "ok";
export type MaintenanceStatus = { key: MessageKey; tone: MaintenanceStatusTone };

/** 状态按「越影响继续使用越靠前」判，一个会话只显示一个主状态。 */
export function maintenanceStatus(entry: MaintenanceEntry, running = false): MaintenanceStatus {
  if (entry.error) return { key: "sessionMaintenance.status.error", tone: "bad" };
  if (entry.unsupported) return { key: "sessionMaintenance.status.unsupported", tone: "warn" };
  if (entry.runtime_missing) return { key: "sessionMaintenance.status.runtimeMissing", tone: "bad" };
  if (running) return { key: "sessionMaintenance.status.running", tone: "warn" };
  if (entry.image_bytes > 0 || (entry.attachment_bytes ?? 0) > 0) {
    return { key: "sessionMaintenance.status.contextHeavy", tone: "warn" };
  }
  return { key: "sessionMaintenance.status.ok", tone: "ok" };
}

export function maintenanceCanRescue(entry: MaintenanceEntry): boolean {
  return (
    !entry.error &&
    !entry.unsupported &&
    (entry.image_bytes > 0 || (entry.attachment_bytes ?? 0) > 0)
  );
}

export type RescueTotals = {
  images: number;
  imageBytes: number;
  attachments: number;
  attachmentBytes: number;
  reclaimed: number;
  backupPath?: string;
};

export function sumRescuePreviews(previews: readonly MaintenanceRescuePreview[]): RescueTotals {
  const totals: RescueTotals = {
    images: 0,
    imageBytes: 0,
    attachments: 0,
    attachmentBytes: 0,
    reclaimed: 0,
  };
  for (const preview of previews) {
    totals.images += preview.images ?? 0;
    totals.imageBytes += preview.image_bytes ?? 0;
    totals.attachments += preview.attachments ?? 0;
    totals.attachmentBytes += preview.attachment_bytes ?? 0;
    totals.reclaimed += preview.reclaimed_bytes ?? 0;
    if (!totals.backupPath && preview.backup_path) totals.backupPath = preview.backup_path;
  }
  return totals;
}

/** 相同路径可能被多次清理；按结果累加，不让「回收前后」被重复计数。 */
export function maintenanceReclaim(beforeBytes: number, results: readonly MaintenanceCleanResult[]) {
  const reclaimed = results.reduce((sum, result) => sum + Math.max(0, result.reclaimed_bytes ?? 0), 0);
  const removedImages = results.reduce((sum, result) => sum + Math.max(0, result.removed_images ?? 0), 0);
  return {
    before: beforeBytes,
    after: Math.max(0, beforeBytes - reclaimed),
    reclaimed,
    removedImages,
    purged: results.some((result) => result.purged),
  };
}