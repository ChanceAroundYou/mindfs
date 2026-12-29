import { DETAILS_FONT_SIZE, DETAILS_LINE_HEIGHT, quotaCloseStyle, quotaErrorStyle } from "./quotaStyles";
import React from "react";
import { AgentStatusDialog } from "./AgentStatusDialog";
import { useI18n } from "../../i18n/index";
import { useAntigravityQuota, type AntigravityQuotaIndicatorProps } from "./useAntigravityQuota";
import { AgentStatusChip } from "./AgentStatusChip";

// 详情弹层内所有文字统一一档字号，只靠字重区分层级（与 Codex 限额详情一致）。

export function AntigravityQuotaIndicator(props: AntigravityQuotaIndicatorProps) {
  const { agent } = props;
  const { t } = useI18n();
  const {
    status,
    loading,
    error,
    rows,
    tightest,
    detailsOpen,
    setDetailsOpen,
  } = useAntigravityQuota(props);

  if (agent !== "antigravity") return null;
  if (!status?.available || rows.length === 0) return null;

  const chipPercent =
    tightest?.remaining === null || tightest?.remaining === undefined
      ? loading
        ? "··"
        : "—"
      : `${tightest.remaining}%`;
  const chipName = tightest ? tightest.label : "";
  const chipSummary = tightest
    ? tightest.resetText
      ? t("codexLimit.limitValueWithReset", { name: chipName, percent: chipPercent, time: tightest.resetText })
      : t("codexLimit.limitValue", { name: chipName, percent: chipPercent })
    : "";
  const chipTitle = tightest
    ? tightest.resetText
      ? t("codexLimit.limitTitle", { name: chipName, percent: chipPercent, time: tightest.resetText })
      : chipSummary
    : "";
  const chipHint = t("codexLimit.badgeTitle", { summary: chipTitle });

  const details = detailsOpen ? (
    <AgentStatusDialog titleId="antigravity-quota-details-title" width={390} onClose={() => setDetailsOpen(false)}>
        <h2 id="antigravity-quota-details-title" style={{ margin: 0, fontSize: DETAILS_FONT_SIZE, lineHeight: DETAILS_LINE_HEIGHT, fontWeight: 700, color: "var(--text-primary)" }}>{t("antigravityQuota.detailsTitle")}</h2>
        <div style={{ marginTop: "14px", border: "1px solid var(--border-color)", borderRadius: "10px", overflow: "hidden" }}>
          {rows.length === 0 ? (
            <div style={{ padding: "18px 10px", textAlign: "center", color: "var(--text-secondary)", fontSize: DETAILS_FONT_SIZE, lineHeight: DETAILS_LINE_HEIGHT }}>
              {loading ? t("common.loading") : t("antigravityQuota.detailsEmpty")}
            </div>
          ) : rows.map((row, index) => {
            const percent = row.remaining === null ? (loading ? "··" : "—") : `${row.remaining}%`;
            const newBucket = index === 0 || rows[index - 1].bucket !== row.bucket;
            return (
              <React.Fragment key={row.key}>
                {newBucket ? (
                  <div style={{ padding: "10px 12px 6px", color: "var(--accent-color)", fontSize: DETAILS_FONT_SIZE, lineHeight: DETAILS_LINE_HEIGHT, fontWeight: 700, borderTop: index === 0 ? "none" : "1px solid var(--border-color)" }}>{row.bucket}</div>
                ) : null}
                <div style={{ display: "flex", justifyContent: "space-between", alignItems: "flex-start", gap: "12px", padding: newBucket ? "4px 12px 10px" : "10px 12px", borderTop: newBucket ? "none" : "1px solid var(--border-color)", fontSize: DETAILS_FONT_SIZE, lineHeight: DETAILS_LINE_HEIGHT }}>
                  <span style={{ color: "var(--text-secondary)", fontWeight: 650 }}>{row.label}</span>
                  <span style={{ display: "flex", flexDirection: "column", alignItems: "flex-end", textAlign: "right", color: "var(--text-secondary)" }}>
                    <span style={{ color: "var(--text-primary)", fontVariantNumeric: "tabular-nums", fontWeight: 650 }}>{t("codexLimit.detailsRemaining", { percent })}</span>
                    {row.resetAtText ? (
                      <span>{t("codexLimit.detailsResetAt", { time: row.resetAtText })}</span>
                    ) : null}
                    {row.resetInText ? (
                      <span>{t("codexLimit.detailsResetIn", { time: row.resetInText })}</span>
                    ) : null}
                  </span>
                </div>
              </React.Fragment>
            );
          })}
        </div>
        {error ? <div style={quotaErrorStyle}>{error}</div> : null}
        <div style={{ display: "flex", justifyContent: "flex-end", marginTop: "18px" }}>
          <button type="button" onClick={() => setDetailsOpen(false)} autoFocus style={quotaCloseStyle}>{t("common.close")}</button>
        </div>
    </AgentStatusDialog>
  ) : null;

  return (
    <>
      <div style={{ display: "inline-flex", flex: "0 0 auto", alignItems: "center", gap: "5px", height: "24px", minWidth: 0 }}>
        {tightest ? (
          <AgentStatusChip
            onClick={() => setDetailsOpen(true)}
            aria-haspopup="dialog"
            aria-expanded={detailsOpen}
            title={chipHint}
            aria-label={chipHint}
            >
            {chipSummary}
          </AgentStatusChip>
        ) : null}
      </div>
      {details}
    </>
  );
}