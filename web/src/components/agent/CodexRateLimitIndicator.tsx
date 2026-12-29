import { DETAILS_FONT_SIZE, DETAILS_LINE_HEIGHT, quotaCloseStyle, quotaErrorStyle } from "./quotaStyles";
import React from "react";
import { AgentStatusDialog } from "./AgentStatusDialog";
import { useI18n } from "../../i18n/index";
import { useCodexRateLimit, type CodexRateLimitIndicatorProps } from "./useCodexRateLimit";
import { AgentStatusChip } from "./AgentStatusChip";

// 详情弹层内所有文字（标题、标签、数值、时间、按钮）统一一档字号，只靠字重区分层级。

export function CodexRateLimitIndicator(props: CodexRateLimitIndicatorProps) {
  const { agent } = props;
  const { t } = useI18n();
  const {
    status,
    loading,
    confirmOpen,
    detailsOpen,
    resetting,
    resetOutcome,
    error,
    limits,
    tightestLimit,
    resetCount,
    canReset,
    firstCredit,
    setConfirmOpen,
    setDetailsOpen,
    setResetOutcome,
    setError,
    handleReset,
  } = useCodexRateLimit(props);

  if (agent !== "codex") return null;
  if (!status?.uses_chatgpt_plan) return null;

  const modal = confirmOpen ? (
    <AgentStatusDialog titleId="codex-reset-title" width={390} onClose={() => setConfirmOpen(false)} busy={resetting}>
        <div>
          <div style={{ minWidth: 0 }}>
            <h2 id="codex-reset-title" style={{ margin: 0, fontSize: "16px", lineHeight: 1.35, color: "var(--text-primary)" }}>{t("codexLimit.confirmTitle")}</h2>
            <p style={{ margin: "7px 0 0", fontSize: "13px", lineHeight: 1.6, color: "var(--text-secondary)" }}>
              {t("codexLimit.confirmDescription", { count: resetCount })}
            </p>
            {firstCredit?.description ? <p style={{ margin: "8px 0 0", fontSize: "12px", lineHeight: 1.5, color: "var(--text-secondary)" }}>{firstCredit.description}</p> : null}
          </div>
        </div>
        {resetOutcome === "nothingToReset" ? <div style={{ marginTop: "14px", padding: "9px 11px", borderRadius: "9px", background: "rgba(245, 158, 11, 0.10)", color: "var(--status-warn-text)", fontSize: "12px" }}>{t("codexLimit.nothingToReset")}</div> : null}
        {resetOutcome === "noCredit" ? <div style={{ marginTop: "14px", padding: "9px 11px", borderRadius: "9px", background: "rgba(220, 38, 38, 0.09)", color: "var(--status-bad-text)", fontSize: "12px" }}>{t("codexLimit.noCredit")}</div> : null}
        {error ? <div style={{ marginTop: "14px", padding: "9px 11px", borderRadius: "9px", background: "rgba(220, 38, 38, 0.09)", color: "var(--status-bad-text)", fontSize: "12px", overflowWrap: "anywhere" }}>{error}</div> : null}
        <div style={{ display: "flex", justifyContent: "flex-end", gap: "8px", marginTop: "18px" }}>
          <button type="button" onClick={() => setConfirmOpen(false)} disabled={resetting} autoFocus style={{ height: "34px", padding: "0 14px", borderRadius: "9px", border: "1px solid var(--panel-border)", background: "transparent", color: "var(--text-primary)", cursor: resetting ? "not-allowed" : "pointer", fontWeight: 650 }}>{t("common.cancel")}</button>
          <button type="button" onClick={() => void handleReset()} disabled={resetting || !canReset} style={{ height: "34px", padding: "0 14px", borderRadius: "9px", border: "none", background: "#b45309", color: "#fff", cursor: resetting ? "wait" : "pointer", fontWeight: 750, opacity: resetting || !canReset ? 0.55 : 1 }}>{resetting ? t("codexLimit.resetting") : t("codexLimit.confirmAction")}</button>
        </div>
    </AgentStatusDialog>
  ) : null;

  // 两条限额收成一个胶囊：只显示剩余最少的窗口，点开才展开完整详情。
  const chipPercent = tightestLimit
    ? tightestLimit.remaining === null
      ? (loading ? "··" : "—")
      : `${tightestLimit.remaining}%`
    : "";
  const chipSummary = tightestLimit
    ? tightestLimit.resetText
      ? t("codexLimit.limitValueWithReset", { name: tightestLimit.label, percent: chipPercent, time: tightestLimit.resetText })
      : t("codexLimit.limitValue", { name: tightestLimit.label, percent: chipPercent })
    : "";
  const chipTitle = tightestLimit
    ? tightestLimit.resetText
      ? t("codexLimit.limitTitle", { name: tightestLimit.label, percent: chipPercent, time: tightestLimit.resetText })
      : chipSummary
    : "";
  const chipHint = t("codexLimit.badgeTitle", { summary: chipTitle });

  const details = detailsOpen ? (
    <AgentStatusDialog titleId="codex-limit-details-title" width={390} onClose={() => setDetailsOpen(false)}>
        <h2 id="codex-limit-details-title" style={{ margin: 0, fontSize: DETAILS_FONT_SIZE, lineHeight: DETAILS_LINE_HEIGHT, fontWeight: 700, color: "var(--text-primary)" }}>{t("codexLimit.detailsTitle")}</h2>
        <div style={{ marginTop: "14px", border: "1px solid var(--border-color)", borderRadius: "10px", overflow: "hidden" }}>
          {limits.length === 0 ? (
            <div style={{ padding: "18px 10px", textAlign: "center", color: "var(--text-secondary)", fontSize: DETAILS_FONT_SIZE, lineHeight: DETAILS_LINE_HEIGHT }}>
              {loading ? t("common.loading") : t("codexLimit.detailsEmpty")}
            </div>
          ) : limits.map((limit, index) => {
            const percent = limit.remaining === null ? (loading ? "··" : "—") : `${limit.remaining}%`;
            return (
              <div key={limit.id} style={{ display: "flex", justifyContent: "space-between", alignItems: "flex-start", gap: "12px", padding: "10px 12px", borderTop: index === 0 ? "none" : "1px solid var(--border-color)", fontSize: DETAILS_FONT_SIZE, lineHeight: DETAILS_LINE_HEIGHT }}>
                <span style={{ color: "var(--text-secondary)", fontWeight: 650 }}>{limit.label}</span>
                <span style={{ display: "flex", flexDirection: "column", alignItems: "flex-end", textAlign: "right", color: "var(--text-secondary)" }}>
                  <span style={{ color: "var(--text-primary)", fontVariantNumeric: "tabular-nums", fontWeight: 650 }}>{t("codexLimit.detailsRemaining", { percent })}</span>
                  {limit.resetAtText ? (
                    <span>{t("codexLimit.detailsResetAt", { time: limit.resetAtText })}</span>
                  ) : null}
                  {limit.resetInText ? (
                    <span>{t("codexLimit.detailsResetIn", { time: limit.resetInText })}</span>
                  ) : null}
                </span>
              </div>
            );
          })}
          {status ? (
            <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center", gap: "12px", padding: "10px 12px", borderTop: limits.length === 0 ? "none" : "1px solid var(--border-color)", color: "var(--text-primary)", fontSize: DETAILS_FONT_SIZE, lineHeight: DETAILS_LINE_HEIGHT }}>
              <span style={{ color: "var(--text-secondary)", fontWeight: 650 }}>{t("codexLimit.reset")}</span>
              <span style={{ display: "inline-flex", alignItems: "center", gap: "8px" }}>
                <span style={{ fontVariantNumeric: "tabular-nums", fontWeight: 650 }}>{t("codexLimit.detailsResetCredits", { count: resetCount })}</span>
                <button
                  type="button"
                  onClick={() => { setResetOutcome(""); setError(""); setDetailsOpen(false); setConfirmOpen(true); }}
                  disabled={!canReset}
                  title={canReset ? t("codexLimit.resetAvailable", { count: resetCount }) : error || t("codexLimit.resetUnavailable")}
                  style={{ height: "24px", padding: "0 10px", borderRadius: "7px", border: canReset ? "1px solid rgba(180, 83, 9, 0.24)" : "1px solid var(--border-color)", background: canReset ? "linear-gradient(rgba(245, 158, 11, 0.10), rgba(245, 158, 11, 0.10)), var(--mobile-overlay-bg)" : "transparent", color: canReset ? "var(--status-warn-text)" : "var(--text-secondary)", fontSize: DETAILS_FONT_SIZE, fontWeight: 700, lineHeight: 1, cursor: canReset ? "pointer" : "not-allowed", opacity: canReset ? 1 : 0.55 }}
                >
                  {t("codexLimit.resetAction")}
                </button>
              </span>
            </div>
          ) : null}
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
        {tightestLimit ? (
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
      {modal}
      {details}
    </>
  );
}
