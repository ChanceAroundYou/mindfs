// 会话维护的词汇、分组与摘要。
//
// 放在 shared 的理由和 syncConflicts.ts 相同：视图不能 import services，而「哪些会话
// 要提示」「清理前后怎么算」「事件从哪来」既是渲染依据、也是用例钉的对象，必须是纯函数。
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

export type MaintenanceLockResult = {
  removed?: string[];
  failed?: string[];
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

/** 与后端 RuntimeIssueView 一一对应。 */
export type RuntimeIssue = {
  session_key: string;
  agent: string;
  path: string;
  class: string;
  root_id?: string;
  project_name?: string;
  session_name?: string;
};

export type RuntimeIssueReport = {
  scanned: number;
  issues: RuntimeIssue[];
};

export type RuntimeSweepReport = {
  scanned: number;
  repaired: number;
  skipped: number;
  failed: number;
  details?: string[];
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

/** 一个会话只落一个分组；优先级按「越需要处理越靠前」排。 */
export const MAINTENANCE_GROUP_ORDER = ["attention", "images", "runtime", "clean"] as const;
export type MaintenanceGroupKey = (typeof MAINTENANCE_GROUP_ORDER)[number];

const GROUP_LABELS: Record<MaintenanceGroupKey, MessageKey> = {
  attention: "sessionMaintenance.group.attention",
  images: "sessionMaintenance.group.images",
  runtime: "sessionMaintenance.group.runtime",
  clean: "sessionMaintenance.group.clean",
};

export type MaintenanceGroup = {
  key: MaintenanceGroupKey;
  label: MessageKey;
  entries: MaintenanceEntry[];
};

export function maintenanceGroupKey(entry: MaintenanceEntry): MaintenanceGroupKey {
  if (entry.error || entry.unsupported) return "attention";
  if (entry.runtime_missing) return "runtime";
  if (entry.image_bytes > 0) return "images";
  return "clean";
}

/** 空组不返回：面板只渲染有内容的组。 */
export function groupMaintenanceEntries(report: MaintenanceReport | null): MaintenanceGroup[] {
  const byKey = new Map<MaintenanceGroupKey, MaintenanceEntry[]>();
  for (const entry of report?.sessions ?? []) {
    const key = maintenanceGroupKey(entry);
    const list = byKey.get(key);
    if (list) list.push(entry);
    else byKey.set(key, [entry]);
  }
  return MAINTENANCE_GROUP_ORDER.flatMap((key) => {
    const entries = byKey.get(key);
    return entries?.length ? [{ key, label: GROUP_LABELS[key], entries }] : [];
  });
}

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

export function maintenanceCapabilityKeys(entry: MaintenanceEntry, canRepoint: boolean): MessageKey[] {
  const capabilities = maintenanceCapabilities(entry);
  const keys: MessageKey[] = ["sessionMaintenance.cap.diagnose"];
  if (capabilities.cleanImages) keys.push("sessionMaintenance.cap.cleanImages");
  if (capabilities.purgeEmpty) keys.push("sessionMaintenance.cap.purgeEmpty");
  if (canRepoint) keys.push("sessionMaintenance.cap.repoint");
  return keys;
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

export function maintenanceNeedsAttention(entry: MaintenanceEntry): boolean {
  return (
    !!entry.error ||
    !!entry.unsupported ||
    entry.runtime_missing ||
    entry.image_bytes > 0 ||
    (entry.attachment_bytes ?? 0) > 0
  );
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

/** 只返回需要处理的组；「无需处理」不铺成全量清单。 */
export function actionableMaintenanceGroups(report: MaintenanceReport | null): MaintenanceGroup[] {
  return groupMaintenanceEntries(report).filter((group) => group.key !== "clean");
}

export type MaintenanceSummary = {
  scanned: number;
  actionable: number;
  imageSessions: number;
  attachmentSessions: number;
  runtimeMissing: number;
  attention: number;
  clean: number;
};

export function summarizeMaintenance(report: MaintenanceReport | null): MaintenanceSummary {
  const summary: MaintenanceSummary = {
    scanned: report?.scanned ?? 0,
    actionable: 0,
    imageSessions: 0,
    attachmentSessions: 0,
    runtimeMissing: 0,
    attention: 0,
    clean: 0,
  };
  for (const entry of report?.sessions ?? []) {
    if (!maintenanceNeedsAttention(entry)) {
      summary.clean += 1;
      continue;
    }
    summary.actionable += 1;
    if (entry.image_bytes > 0) summary.imageSessions += 1;
    if ((entry.attachment_bytes ?? 0) > 0) summary.attachmentSessions += 1;
    if (entry.runtime_missing) summary.runtimeMissing += 1;
    if (entry.error || entry.unsupported) summary.attention += 1;
  }
  return summary;
}

export type HealthRow = {
  key: string;
  sessionKey: string;
  rootId?: string;
  agent: string;
  projectName?: string;
  sessionName?: string;
  modifiedAt?: number;
  entry?: MaintenanceEntry;
  issue?: RuntimeIssue;
};

function healthRowKey(rootId: string | undefined, sessionKey: string): string {
  return `${rootId ?? ""}\0${sessionKey}`;
}

function healthRowRank(row: HealthRow): number {
  if (row.entry?.error || row.issue) return 0;
  if (row.entry?.unsupported || row.entry?.runtime_missing) return 1;
  if ((row.entry?.image_bytes ?? 0) > 0) return 2;
  if ((row.entry?.attachment_bytes ?? 0) > 0) return 3;
  return 4;
}

/**
 * 把运行时巡检与诊断结果按会话合并：同一个会话不再在两个分组里各出现一次，
 * 每行只有一条「打开维护」入口。
 */
export function mergeHealthRows(
  report: MaintenanceReport | null,
  issues: readonly RuntimeIssue[],
): HealthRow[] {
  const rows = new Map<string, HealthRow>();
  const upsert = (rootId: string | undefined, sessionKey: string, patch: Partial<HealthRow>) => {
    const key = healthRowKey(rootId, sessionKey);
    const existing = rows.get(key);
    if (existing) {
      rows.set(key, {
        ...existing,
        agent: patch.agent || existing.agent,
        projectName: patch.projectName ?? existing.projectName,
        sessionName: patch.sessionName ?? existing.sessionName,
        modifiedAt: patch.modifiedAt ?? existing.modifiedAt,
        entry: patch.entry ?? existing.entry,
        issue: patch.issue ?? existing.issue,
      });
      return;
    }
    rows.set(key, {
      key,
      sessionKey,
      rootId,
      agent: patch.agent ?? "",
      ...patch,
    });
  };
  for (const entry of report?.sessions ?? []) {
    if (!maintenanceNeedsAttention(entry)) continue;
    upsert(entry.root_id, entry.session_key, {
      agent: entry.agent,
      projectName: entry.project_name,
      sessionName: entry.session_name,
      modifiedAt: entry.modified_at,
      entry,
    });
  }
  for (const issue of issues) {
    upsert(issue.root_id, issue.session_key, {
      agent: issue.agent,
      projectName: issue.project_name,
      sessionName: issue.session_name,
      issue,
    });
  }
  return [...rows.values()].sort(
    (a, b) =>
      healthRowRank(a) - healthRowRank(b) ||
      (a.projectName ?? "").localeCompare(b.projectName ?? "") ||
      (a.entry?.session_name ?? a.sessionName ?? a.sessionKey).localeCompare(
        b.entry?.session_name ?? b.sessionName ?? b.sessionKey,
      ),
  );
}

/** 体检首屏只聚焦当前会话；这才是「以当前会话为中心」而不是把全量结果铺开。 */
export function focusHealthRow(
  report: MaintenanceReport | null,
  issues: readonly RuntimeIssue[],
  focus: { sessionKey?: string; rootId?: string } | null,
): HealthRow | null {
  const sessionKey = focus?.sessionKey?.trim();
  if (!sessionKey) return null;
  const sameSession = (rootId?: string) =>
    !focus?.rootId || !rootId || rootId === focus.rootId;
  const entry = (report?.sessions ?? []).find(
    (item) => item.session_key === sessionKey && sameSession(item.root_id),
  );
  const issue = issues.find(
    (item) => item.session_key === sessionKey && sameSession(item.root_id),
  );
  if (!entry && !issue) return null;
  const rootId = focus?.rootId ?? entry?.root_id ?? issue?.root_id;
  return {
    key: healthRowKey(rootId, sessionKey),
    sessionKey,
    rootId,
    agent: entry?.agent || issue?.agent || "",
    projectName: entry?.project_name ?? issue?.project_name,
    sessionName: entry?.session_name ?? issue?.session_name,
    modifiedAt: entry?.modified_at,
    entry,
    issue,
  };
}

export type HealthSortMode = "recent" | "severity" | "project";
export type HealthFilter = "all" | "images" | "attachments" | "runtime";

function healthRowName(row: HealthRow): string {
  return row.entry?.session_name ?? row.sessionName ?? row.sessionKey;
}

/** 排序规则固定为「最近写入 → 问题严重度 → 项目/会话名」，不会按数组顺序随便截断。 */
export function sortHealthRows(rows: readonly HealthRow[], mode: HealthSortMode): HealthRow[] {
  const sorted = [...rows];
  sorted.sort((a, b) => {
    if (mode === "recent") {
      const recent = (b.modifiedAt ?? 0) - (a.modifiedAt ?? 0);
      if (recent !== 0) return recent;
    }
    if (mode === "recent" || mode === "severity") {
      const severity = healthRowRank(a) - healthRowRank(b);
      if (severity !== 0) return severity;
    }
    return (
      (a.projectName ?? "").localeCompare(b.projectName ?? "") ||
      healthRowName(a).localeCompare(healthRowName(b))
    );
  });
  return sorted;
}

export function healthRowMatchesFilter(row: HealthRow, filter: HealthFilter): boolean {
  if (filter === "all") return true;
  if (filter === "runtime") return !!row.issue || !!row.entry?.runtime_missing;
  if (filter === "images") return !!row.entry?.image_bytes;
  return !!row.entry?.attachment_bytes;
}

export function filterHealthRows(rows: readonly HealthRow[], filter: HealthFilter): HealthRow[] {
  return rows.filter((row) => healthRowMatchesFilter(row, filter));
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

const RUNTIME_CLASS_LABELS: Record<string, MessageKey> = {
  "worktree-missing": "sessionHealth.class.worktree-missing",
  "workdir-missing": "sessionHealth.class.workdir-missing",
};

export function runtimeIssueClassLabel(className: string): MessageKey {
  return RUNTIME_CLASS_LABELS[className] ?? "sessionHealth.class.other";
}

export type RuntimeIssueGroup = {
  className: string;
  label: MessageKey;
  rootIds: string[];
  issues: RuntimeIssue[];
};

/** 按类别分组、组内按项目与会话键排序，项目多时顺序依然稳定。 */
export function groupRuntimeIssues(issues: readonly RuntimeIssue[]): RuntimeIssueGroup[] {
  const byClass = new Map<string, RuntimeIssue[]>();
  for (const issue of issues) {
    const list = byClass.get(issue.class);
    if (list) list.push(issue);
    else byClass.set(issue.class, [issue]);
  }
  return [...byClass.entries()]
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([className, list]) => {
      const sorted = [...list].sort(
        (a, b) => (a.root_id ?? "").localeCompare(b.root_id ?? "") || a.session_key.localeCompare(b.session_key),
      );
      return {
        className,
        label: runtimeIssueClassLabel(className),
        rootIds: [...new Set(sorted.map((issue) => issue.root_id).filter(Boolean))] as string[],
        issues: sorted,
      };
    });
}
