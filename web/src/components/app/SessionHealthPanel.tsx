// 侧栏 ⋯「会话体检」：跨项目列出需要处理的会话与运行时问题，一键修复 + 清死锁。
// 这里只渲染与点击；读取、巡检、清理全在 useSessionMaintenance，视图不 import services。
//
// 列表刻意不铺「无需处理」的全量会话：每行是一个可点击的会话摘要（编号/来源/大小/
// 状态各有标签），运行时问题与诊断结果按会话合并，避免同一会话重复出现多次。
import React from "react";
import { createPortal } from "react-dom";
import { useSessionMaintenance } from "../../hooks/useSessionMaintenance";
import { useI18n } from "../../i18n/index";
import {
  SESSION_MAINTENANCE_EVENT,
  agentDisplayName,
  filterHealthRows,
  focusHealthRow,
  formatMaintenanceBytes,
  maintenanceReadings,
  maintenanceStatus,
  mergeHealthRows,
  runtimeIssueClassLabel,
  shortSessionKey,
  sortHealthRows,
  summarizeMaintenance,
  type HealthFilter,
  type HealthRow,
  type HealthSortMode,
} from "../../shared/sessionMaintenance";
import { PanelShell } from "../shell/PanelShell";

const BUTTON_STYLE: React.CSSProperties = {
  padding: "4px 10px",
  borderRadius: 7,
  border: "1px solid var(--border-color)",
  background: "transparent",
  color: "var(--text-primary, inherit)",
  font: "inherit",
  fontSize: 12,
  cursor: "pointer",
};

const CARD_STYLE: React.CSSProperties = {
  padding: "9px 11px",
  borderRadius: 9,
  border: "1px solid var(--border-color)",
};

const LABEL_STYLE: React.CSSProperties = {
  fontSize: 11,
  color: "var(--text-secondary)",
};

const CHIP_STYLE: React.CSSProperties = {
  display: "inline-flex",
  gap: 6,
  alignItems: "baseline",
  padding: "2px 8px",
  borderRadius: 999,
  border: "1px solid var(--border-color)",
  fontSize: 11,
};

const SELECT_STYLE: React.CSSProperties = {
  padding: "3px 6px",
  borderRadius: 7,
  border: "1px solid var(--border-color)",
  background: "transparent",
  color: "inherit",
  font: "inherit",
  fontSize: 11,
};

const STATUS_COLORS: Record<string, string> = {
  bad: "var(--status-bad)",
  warn: "var(--status-warn, #b45309)",
  ok: "var(--status-good, #15803d)",
};

export type SessionHealthPanelProps = {
  rootIds?: string[];
};

function HealthRowView({ row, onOpen, emphasis = false }: { row: HealthRow; onOpen: () => void; emphasis?: boolean }) {
  const { t } = useI18n();
  const status = row.entry
    ? maintenanceStatus(row.entry)
    : { key: "sessionHealth.status.issue" as const, tone: "bad" as const };
  const title = row.entry?.session_name || row.sessionName || shortSessionKey(row.sessionKey);
  return (
    <button
      type="button"
      style={{
        ...CARD_STYLE,
        borderColor: emphasis ? "var(--accent-color, #2563eb)" : undefined,
        width: "100%",
        textAlign: "left",
        background: "transparent",
        color: "inherit",
        font: "inherit",
        cursor: "pointer",
        marginBottom: 6,
      }}
      onClick={onOpen}
      aria-label={t("sessionHealth.openDetail")}
    >
      <div style={{ display: "flex", justifyContent: "space-between", gap: 8, alignItems: "start" }}>
        <span style={{ fontSize: 13, fontWeight: 600, overflowWrap: "anywhere" }}>{title}</span>
        <span style={{ display: "inline-flex", alignItems: "center", gap: 8, flexShrink: 0 }}>
          {emphasis ? (
            <span style={{ fontSize: 11, color: "var(--accent-color, #2563eb)" }}>{t("sessionHealth.openMaintenance")}</span>
          ) : null}
          <span style={{ ...CHIP_STYLE, color: STATUS_COLORS[status.tone], borderColor: STATUS_COLORS[status.tone] }}>
            {t(status.key)}
          </span>
        </span>
      </div>
      <div style={{ ...LABEL_STYLE, marginTop: 3 }}>
        {[row.entry?.project_name || row.projectName, agentDisplayName(row.agent), shortSessionKey(row.sessionKey)]
          .filter(Boolean)
          .join(" · ")}
      </div>
      {row.issue ? (
        <div style={{ ...LABEL_STYLE, marginTop: 4, overflowWrap: "anywhere" }}>
          {t(runtimeIssueClassLabel(row.issue.class))}：{row.issue.path}
        </div>
      ) : null}
      {row.entry ? (
        <div style={{ display: "flex", gap: 6, flexWrap: "wrap", marginTop: 6 }}>
          {maintenanceReadings(row.entry).map((reading) => (
            <span key={reading.key} style={CHIP_STYLE}>
              <span style={{ color: "var(--text-secondary)" }}>{t(reading.label)}</span>
              <span>{reading.value}</span>
            </span>
          ))}
        </div>
      ) : null}
    </button>
  );
}

export function SessionHealthPanel({ rootIds = [] }: SessionHealthPanelProps) {
  const control = useSessionMaintenance({ mode: "health", rootIds });
  const { t } = useI18n();
  const [otherSort, setOtherSort] = React.useState<HealthSortMode>("recent");
  const [otherFilter, setOtherFilter] = React.useState<HealthFilter>("all");
  if (!control.open) return null;

  const rows = mergeHealthRows(control.report, control.issues);
  const summary = summarizeMaintenance(control.report);
  const busy = control.busy !== null;
  // 首屏只放当前会话；其余会话仍然完整保留，只是收进「其他 N 个」次级入口。
  const focusRow = focusHealthRow(control.report, control.issues, control.target);
  const focused = !!control.target?.sessionKey;
  const otherRows = focusRow ? rows.filter((row) => row.key !== focusRow.key) : rows;
  const visibleOthers = filterHealthRows(sortHealthRows(otherRows, otherSort), otherFilter);

  const openSession = (row: HealthRow) => {
    window.dispatchEvent(
      new CustomEvent(SESSION_MAINTENANCE_EVENT, {
        detail: {
          sessionKey: row.sessionKey,
          rootId: row.rootId ?? row.entry?.root_id,
          agent: row.agent || row.entry?.agent,
        },
      }),
    );
  };

  const filterOptions: { key: HealthFilter; label: string }[] = [
    { key: "all", label: t("sessionHealth.filter.all") },
    { key: "images", label: t("sessionHealth.filter.images") },
    { key: "attachments", label: t("sessionHealth.filter.attachments") },
    { key: "runtime", label: t("sessionHealth.filter.runtime") },
  ];

  return createPortal(
    <PanelShell title={t("sessionHealth.title")} width={640} showCloseButton onClose={control.close}>
      <div style={{ display: "flex", flexDirection: "column", gap: 10 }}>
        {control.report ? (
          <div style={CARD_STYLE}>
            <div style={{ fontSize: 13, fontWeight: 600 }}>
              {t("sessionHealth.summary", { scanned: summary.scanned, count: summary.actionable })}
            </div>
            <div style={{ ...LABEL_STYLE, marginTop: 4 }}>
              {t("sessionHealth.summaryDetail", {
                images: summary.imageSessions,
                attachments: summary.attachmentSessions,
                runtime: summary.runtimeMissing,
              })}
            </div>
          </div>
        ) : null}

        {focusRow ? (
          <section style={{ display: "flex", flexDirection: "column", gap: 4 }}>
            <div style={{ ...LABEL_STYLE, fontWeight: 600 }}>{t("sessionHealth.focus")}</div>
            <HealthRowView row={focusRow} emphasis onOpen={() => openSession(focusRow)} />
            <div style={{ ...LABEL_STYLE }}>
              {t("sessionHealth.focusHint", { count: otherRows.length })}
            </div>
          </section>
        ) : focused ? (
          <div style={{ ...LABEL_STYLE }}>{t("sessionHealth.focusMissing")}</div>
        ) : null}

        {focused ? (
          otherRows.length > 0 ? (
            <details style={CARD_STYLE}>
              <summary style={{ cursor: "pointer", fontSize: 13, fontWeight: 600 }}>
                {t("sessionHealth.others", { count: otherRows.length })}
              </summary>
              <div style={{ display: "flex", gap: 6, flexWrap: "wrap", alignItems: "center", marginTop: 8 }}>
                <label style={LABEL_STYLE} htmlFor="session-health-sort">
                  {t("sessionHealth.sort")}
                </label>
                <select
                  id="session-health-sort"
                  value={otherSort}
                  onChange={(event) => setOtherSort(event.target.value as HealthSortMode)}
                  style={SELECT_STYLE}
                >
                  <option value="recent">{t("sessionHealth.sort.recent")}</option>
                  <option value="severity">{t("sessionHealth.sort.severity")}</option>
                  <option value="project">{t("sessionHealth.sort.project")}</option>
                </select>
                {filterOptions.map((option) => (
                  <button
                    key={option.key}
                    type="button"
                    style={{
                      ...BUTTON_STYLE,
                      padding: "3px 8px",
                      fontSize: 11,
                      borderColor: otherFilter === option.key ? "var(--accent-color, #2563eb)" : undefined,
                      color: otherFilter === option.key ? "var(--accent-color, #2563eb)" : undefined,
                    }}
                    onClick={() => setOtherFilter(option.key)}
                  >
                    {option.label}
                  </button>
                ))}
              </div>
              <div style={{ marginTop: 8 }}>
                {visibleOthers.length > 0 ? (
                  visibleOthers.map((row) => (
                    <HealthRowView key={row.key} row={row} onOpen={() => openSession(row)} />
                  ))
                ) : (
                  <div style={{ ...LABEL_STYLE }}>{t("sessionHealth.filterNone")}</div>
                )}
              </div>
            </details>
          ) : (
            <div style={{ ...LABEL_STYLE }}>{t("sessionHealth.othersNone")}</div>
          )
        ) : (
          <>
            {rows.length === 0 && control.report ? (
              <div style={{ fontSize: 13, color: "var(--text-secondary)" }}>{t("sessionHealth.noIssues")}</div>
            ) : null}
            {rows.map((row) => (
              <HealthRowView key={row.key} row={row} onOpen={() => openSession(row)} />
            ))}
          </>
        )}

        {summary.clean > 0 ? (
          <div style={{ ...LABEL_STYLE }}>
            {t("sessionHealth.otherOk", { count: summary.clean })}
          </div>
        ) : null}

        {rows.length > 0 ? (
          <div style={{ ...LABEL_STYLE }}>
            {t("sessionHealth.reclaimable", {
              size: formatMaintenanceBytes(
                (control.report?.sessions ?? []).reduce(
                  (sum, entry) => sum + entry.image_bytes + (entry.attachment_bytes ?? 0),
                  0,
                ),
              ),
            })}
          </div>
        ) : null}

        <details style={CARD_STYLE}>
          <summary style={{ cursor: "pointer", fontSize: 13, fontWeight: 600 }}>
            {t("sessionHealth.otherActions")}
          </summary>
          <div style={{ display: "flex", gap: 6, flexWrap: "wrap", marginTop: 8 }}>
            {rootIds.length > 0 ? (
              <button
                type="button"
                style={BUTTON_STYLE}
                disabled={busy}
                onClick={() => void control.sweepRuntime()}
              >
                {t("sessionHealth.sweep")}
              </button>
            ) : null}
            {control.report?.stale_locks?.length ? (
              <button type="button" style={BUTTON_STYLE} disabled={busy} onClick={() => void control.cleanLocks()}>
                {t("sessionMaintenance.cleanLocks")}
              </button>
            ) : null}
          </div>
          {control.sweep ? (
            <div style={{ fontSize: 12, marginTop: 8 }}>
              {t("sessionHealth.sweepResult", {
                repaired: control.sweep.repaired,
                skipped: control.sweep.skipped,
                failed: control.sweep.failed,
              })}
              {control.sweep.details?.length ? (
                <pre style={{ whiteSpace: "pre-wrap", fontSize: 11, color: "var(--text-secondary)" }}>
                  {control.sweep.details.join("\n")}
                </pre>
              ) : null}
            </div>
          ) : null}
          {control.lockResult ? (
            <div style={{ fontSize: 12, marginTop: 8 }}>
              {t("sessionMaintenance.lockResult", {
                removed: control.lockResult.removed?.length ?? 0,
                failed: control.lockResult.failed?.length ?? 0,
              })}
            </div>
          ) : null}
        </details>

        {busy ? <div style={{ fontSize: 12, color: "var(--text-secondary)" }}>{t("sessionMaintenance.busy")}</div> : null}
        {control.error ? (
          <div role="alert" style={{ fontSize: 12, color: "var(--status-bad)" }}>
            {t("sessionMaintenance.failed", { reason: control.error })}
          </div>
        ) : null}
      </div>
    </PanelShell>,
    document.body,
  );
}