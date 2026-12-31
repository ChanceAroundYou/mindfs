import React from "react";
import { formatBytes } from "./formatBytes";
import { nativeCompactView } from "./nativeCompactView";
import { AgentStatusDialog } from "./AgentStatusDialog";
import { useI18n } from "../../i18n/index";
import { useContextSaving, type ContextSavingIndicatorProps } from "./useContextSaving";
import { AgentStatusChip } from "./AgentStatusChip";
import { formatTokenAmount, formatWindowAmount } from "./tokenAmount";
import { formatContextWindowPercent } from "../session/sessionViewerFormat";

// Share of the original request saved by folding. One decimal below 10% keeps
// small savings visible ("5.7%") without the noise of false precision above it.
function formatPercent(saved: number, original: number): string | null {
  if (!Number.isFinite(saved) || !Number.isFinite(original) || saved < 0 || original <= 0) return null;
  const percent = (saved * 100) / original;
  if (!Number.isFinite(percent)) return null;
  return `${percent.toFixed(percent < 10 ? 1 : 0)}%`;
}

// Fold latency of one request. Sub-second values stay in ms; longer ones in s.
function formatDuration(ms: number): string | null {
  if (!Number.isFinite(ms) || ms <= 0) return null;
  return ms >= 1000 ? `${(ms / 1000).toFixed(1)} s` : `${Math.round(ms)} ms`;
}

export function ContextSavingIndicator(props: ContextSavingIndicatorProps) {
  const { t } = useI18n();
  const { saving, open, loading, error, savedBytes, hygiene, visible, compacting: compactBusy, setOpen, handleOpen, compact } = useContextSaving(props);

  // Workspace progress supplies numbers during a turn. Fetch full details
  // on demand or when the turn completes, without a second polling loop.
  const live = props.project && !open ? props.projectCompact : undefined;
  const projectStatus = live?.status ?? (props.project && saving ? saving.project_compact_status ?? "unknown" : undefined);
  if (!visible && !projectStatus) return null;

  // An empty Go ledger still serializes a zero-valued latest object.
  const hasSaving = savedBytes > 0 || !!saving?.requests;
  const latest = hasSaving ? saving?.latest : undefined;
  const rows: Array<[string, string]> = [];
  const hygieneBand = hygiene?.state === "hint" || hygiene?.state === "notice";
  const activeMinutes = Math.floor((hygiene?.active_seconds || 0) / 60);
  const used = hygiene?.context_tokens || 0;
  const hygieneTokens = formatWindowAmount(used);
  const contextWindow = hygiene?.context_window_reported ? hygiene.context_window : 0;
  const usage = formatContextWindowPercent({ totalTokens: used, modelContextWindow: contextWindow });
  if (usage) {
    const size = t("contextSaving.hygieneContextValue", {
      tokens: hygieneTokens,
      limit: formatWindowAmount(contextWindow),
    });
    rows.push(
      [t("contextSaving.hygieneContext"), t("contextSaving.savedValue", {
        size, percent: `${usage.percent}%`,
      })],
      [t("contextSaving.remainingWindow"), t("contextSaving.tokensValue", {
        count: formatWindowAmount(Math.max(0, contextWindow - used)),
      })],
    );
    // The latest folded request may predate a change of model or window.
    const pressure = latest?.window_emergency_tokens || 0;
    if (latest?.window_tokens === contextWindow && pressure > 0 && pressure <= contextWindow) {
      rows.push([t("contextSaving.pressureLine"), t("contextSaving.tokensValue", { count: formatWindowAmount(pressure) })]);
    }
  } else if (used > 0) {
    rows.push([t("contextSaving.lastUsage"), t("contextSaving.tokensValue", { count: hygieneTokens })]);
  }
  if (hygiene?.enabled) {
    rows.push([
      t("contextSaving.hygieneActive"),
      t("contextSaving.hygieneDuration", {
        hours: String(Math.floor(activeMinutes / 60)),
        minutes: String(activeMinutes % 60),
      }),
    ]);
  }

  // Compare like-for-like request bodies. The original tool text omits
  // replacement costs and the upstream usage counters serve a different purpose.
  const tokenSized = !!latest && latest.req_tokens_est > 0 && latest.forward_tokens_est > 0;
  const savedTokens = tokenSized ? latest.req_tokens_est - latest.forward_tokens_est : 0;
  const savedLabel = tokenSized ? formatTokenAmount(savedTokens) : formatBytes(savedBytes);
  const savedText = tokenSized ? t("contextSaving.tokensValue", { count: savedLabel }) : savedLabel;
  const billingContext = (latest?.usage_input || 0) + (latest?.usage_cache_creation || 0) + (latest?.usage_cache_read || 0);
  const cacheTotal = billingContext;
  const cachePercent = latest && cacheTotal > 0 ? Math.round((latest.usage_cache_read * 100) / cacheTotal) : null;
  if (latest) {
    const savedPercent = tokenSized
      ? formatPercent(savedTokens, latest.req_tokens_est)
      : formatPercent(savedBytes, latest.req_bytes);
    rows.push([
      tokenSized ? t("contextSaving.badgeSaved") : t("contextSaving.byteReduction"),
      savedPercent ? t("contextSaving.savedValue", { size: savedText, percent: savedPercent }) : savedText,
    ]);
    if (saving && saving.requests > 1) {
      // Mixed legacy rows only have a complete total in bytes.
      const allEstimated = saving.saved_token_samples === saving.requests;
      const totalText = allEstimated
        ? t("contextSaving.tokensValue", { count: formatTokenAmount(saving.total_saved_tokens) })
        : formatBytes(saving.total_saved_bytes);
      rows.push([
        allEstimated ? t("contextSaving.badgeSavedTotal") : t("contextSaving.byteReductionTotal"),
        t("contextSaving.savedTotalValue", { size: totalText }),
      ]);
    }
    rows.push(
      [
        t("contextSaving.badgeBlocks"),
        latest.new_blocks > 0
          ? latest.new_tokens_est > 0
            ? t("contextSaving.blocksSplitTokensValue", { new: String(latest.new_blocks), tokens: formatTokenAmount(latest.new_tokens_est), total: String(latest.blocks) })
            : t("contextSaving.blocksSplitValue", { new: String(latest.new_blocks), total: String(latest.blocks) })
          : t("contextSaving.blocksValue", { count: String(latest.blocks) }),
      ],
      [t("contextSaving.badgeTokens"), t("contextSaving.tokensValue", { count: formatTokenAmount(latest.tokens_est) })],
      [
        t("contextSaving.badgeRewrite"),
        latest.usage_source === "missing" || latest.rewrite_tokens < 0
          ? t("contextSaving.unknown")
          : t("contextSaving.tokensValue", { count: formatTokenAmount(latest.rewrite_tokens) }),
      ],
    );
    if (cachePercent !== null || latest.usage_source === "missing") {
      rows.push([
        t("contextSaving.badgeCacheHit"),
        cachePercent === null
          ? t("contextSaving.unknown")
          : t("contextSaving.cacheHitValue", { percent: `${cachePercent}%`, tokens: formatTokenAmount(latest.usage_cache_read) }),
      ]);
    }
  }
  // The session total is a number, not a footnote: give it the same row shape
  // as every other figure so the panel stays a table, not prose.
  if (saving && saving.total_rewrite_tokens > 0) {
    rows.push([
      t("contextSaving.badgeRewriteTotal"),
      t("contextSaving.tokensValue", { count: formatTokenAmount(saving.total_rewrite_tokens) }),
    ]);
  }
  // Compact default view: what the latest fold did, its estimated net
  // reduction and latency, and how the recent folds went. latest_kind
  // "unknown" must never be read as "reused" — old rows carry new_blocks=0
  // without that meaning.
  const recent = saving?.recent_folds;
  const compactRows: Array<[string, string]> = [];
  if (latest) {
    const kind: "new" | "reused" | "unknown" =
      recent?.latest_kind === "new" || recent?.latest_kind === "reused"
        ? recent.latest_kind
        : latest.new_blocks > 0
          ? "new"
          : "unknown";
    const first = latest.first_forward;
    if (latest.blocks > 0 || !first) {
      compactRows.push([
        t("contextSaving.latestFold"),
        kind === "new" ? t("contextSaving.latestKindNew") : kind === "reused" ? t("contextSaving.latestKindReused") : t("contextSaving.latestKindUnknown"),
      ]);
      if (latest.blocks > 0) {
        compactRows.push([
          t("contextSaving.toolFolds"),
          kind === "new"
            ? t("contextSaving.toolFoldsValue", { new: String(latest.new_blocks), reused: String(Math.max(0, latest.blocks - latest.new_blocks)) })
            : t(kind === "reused" ? "contextSaving.reusedValue" : "contextSaving.blocksValue", { count: String(latest.blocks) }),
        ]);
      }
    }
    if (first && first.blocks > 0) {
      compactRows.push([
        t("contextSaving.firstForward"),
        t("contextSaving.toolFoldsValue", { new: String(first.new_blocks), reused: String(first.reused_blocks) }),
      ]);
    } else if (first && first.archive_failures > 0) {
      compactRows.push([t("contextSaving.firstForward"), t("contextSaving.archiveFallback")]);
    }
    if (tokenSized || savedBytes > 0) {
      const duration = formatDuration(latest.fold_ms);
      compactRows.push([
        tokenSized ? t("contextSaving.badgeSaved") : t("contextSaving.byteReduction"),
        duration ? t("contextSaving.reductionDurationValue", { saved: savedText, ms: duration }) : savedText,
      ]);
    }
  }
  if (recent && recent.requests > 0 && recent.requests === recent.new_batches + recent.reused_only) {
    compactRows.push([
      t("contextSaving.recentRequests", { count: String(recent.requests) }),
      t("contextSaving.recentFoldsValue", { batches: String(recent.new_batches), reusedOnly: String(recent.reused_only) }),
    ]);
  }
  const native = saving?.native_compact ? nativeCompactView(saving.native_compact) : undefined;
  const nativeStatus = native ? {
    ready: t("nativeCompact.ready"), guarded: t("nativeCompact.guarded"),
    off: t("nativeCompact.off"), unknown: t("nativeCompact.unknown"),
  }[native.status] : "";
  if (native) {
    compactRows.unshift(
      [t("nativeCompact.status"), nativeStatus],
      [t("nativeCompact.results"), native.count],
      [t("nativeCompact.latest"), native.latest],
      [t("nativeCompact.total"), native.total],
    );
  }
  const nativeLabel = native && native.status === "ready" && (saving?.native_compact?.results ?? 0) > 0 && (saving?.native_compact?.latest_saved_bytes ?? 0) > 0
    ? t("nativeCompact.badge", { size: native.latest }) : nativeStatus;
  const restricted = projectStatus === "guarded" || projectStatus === "off";
  const projectHint = projectStatus === "guarded" ? t("pr.savingGuard")
    : projectStatus === "off" ? t("pr.noSaving")
    : projectStatus === "ready" ? t("pr.savingHint") : t("pr.savingUnknown");
  const liveTokens = live?.saved_tokens ?? 0;
  const liveLabel = liveTokens > 0 ? formatTokenAmount(liveTokens) : live?.saved_bytes ? formatBytes(live.saved_bytes) : "";
  const liveText = liveTokens > 0 ? t("contextSaving.tokensValue", { count: liveLabel }) : liveLabel;
  const chipLabel = (hasSaving || liveLabel) && !restricted
    ? t("contextSaving.badge", { saved: liveLabel || savedLabel })
    : projectStatus === "ready" ? t("pr.savingReady")
    : projectStatus === "guarded" ? t("pr.savingProtected")
    : projectStatus === "off" ? t("pr.noSaving")
    : projectStatus ? t("pr.savingPending")
    : t("contextSaving.badgeContext", { tokens: hygieneTokens });
  const chipTitle = (hasSaving || liveLabel) && !restricted
    ? t("contextSaving.badgeTitle", { saved: liveText || savedText })
    : projectStatus ? projectHint
    : hygiene?.state === "hint"
      ? t("contextSaving.hygieneHintTitle", { tokens: hygieneTokens })
      : t("contextSaving.hygieneNoticeTitle", { tokens: hygieneTokens });

  const modal = open ? (
    <AgentStatusDialog titleId="context-saving-title" width={440} onClose={() => setOpen(false)} maxHeight={640}>
        <h2 id="context-saving-title" style={{ margin: 0, fontSize: "16px", lineHeight: 1.35, color: "var(--text-primary)" }}>
          {t("contextSaving.title")}
        </h2>
        <div style={{ marginTop: "14px", border: "1px solid var(--border-color)", borderRadius: "10px", overflow: "hidden" }}>
          {loading && !latest ? (
            <div style={{ padding: "18px 10px", textAlign: "center", color: "var(--text-secondary)", fontSize: "12px" }}>{t("common.loading")}</div>
          ) : compactRows.length === 0 ? (
            <div style={{ padding: "18px 10px", textAlign: "center", color: "var(--text-secondary)", fontSize: "12px" }}>{projectStatus ? projectHint : t("contextSaving.empty")}</div>
          ) : compactRows.map(([label, value], index) => (
            <div key={label} style={{ display: "flex", justifyContent: "space-between", gap: "12px", padding: "9px 12px", borderTop: index === 0 ? "none" : "1px solid var(--border-color)", color: "var(--text-primary)", fontSize: "12px" }}>
              <span style={{ color: "var(--text-secondary)" }}>{label}</span>
              <span style={{ fontVariantNumeric: "tabular-nums", fontWeight: 650, textAlign: "right", overflowWrap: "anywhere" }}>{value}</span>
            </div>
          ))}
        </div>
        {restricted && latest && <p style={{ fontSize: "12px", color: "var(--text-secondary)" }}>{projectHint}</p>}
        {rows.length > 0 ? (
          <details>
            <summary style={{ marginTop: "12px", cursor: "pointer", fontSize: "12px", color: "var(--text-secondary)" }}>
              {t("contextSaving.diagnostics")}
            </summary>
            <div style={{ marginTop: "8px", border: "1px solid var(--border-color)", borderRadius: "10px", overflow: "hidden" }}>
              {rows.map(([label, value], index) => (
                <div key={label} style={{ display: "flex", justifyContent: "space-between", gap: "12px", padding: "9px 12px", borderTop: index === 0 ? "none" : "1px solid var(--border-color)", color: "var(--text-primary)", fontSize: "12px" }}>
                  <span style={{ color: "var(--text-secondary)" }}>{label}</span>
                  <span style={{ fontVariantNumeric: "tabular-nums", fontWeight: 650, textAlign: "right", overflowWrap: "anywhere" }}>{value}</span>
                </div>
              ))}
            </div>
            {latest ? (
              <div style={{ marginTop: "8px", fontSize: "12px", lineHeight: 1.6 }}>
                {t("contextSaving.badgeRequest")} · {tokenSized
                  ? t("contextSaving.requestTokensValue", {
                      req: formatTokenAmount(latest.req_tokens_est),
                      forwarded: formatTokenAmount(latest.forward_tokens_est),
                    })
                  : `${formatBytes(latest.req_bytes)} → ${formatBytes(latest.folded_bytes)}`}
                <div style={{ color: "var(--text-secondary)" }}>{t("contextSaving.requestNote")}</div>
              </div>
            ) : null}
          </details>
        ) : null}
        {hygieneBand && hygiene ? (
          <div style={{ marginTop: "8px", padding: "10px 12px", borderRadius: "10px", background: "color-mix(in srgb, var(--status-amber) 10%, transparent)", color: "var(--text-secondary)", fontSize: "12px", lineHeight: 1.6 }}>
            {hygiene.state === "hint"
              ? t("contextSaving.hygieneHintNotice")
              : t("contextSaving.hygieneNoticeNotice")}
          </div>
        ) : null}
        {hygiene?.compact_error || hygiene?.auto_failed ? (
          <div style={{ marginTop: "8px", padding: "10px 12px", borderRadius: "10px", background: "rgba(220, 38, 38, 0.08)", color: "#b91c1c", fontSize: "12px", lineHeight: 1.6 }}>
            {t("contextSaving.hygieneAutoFailed")}
            {hygiene.compact_error ? t("contextSaving.compactFailedDetail", { error: hygiene.compact_error }) : null}
          </div>
        ) : null}
        {error ? <div style={{ marginTop: "10px", padding: "9px 11px", borderRadius: "9px", background: "rgba(220, 38, 38, 0.09)", color: "var(--status-bad-text)", fontSize: "12px", overflowWrap: "anywhere" }}>{error}</div> : null}
        <div style={{ display: "flex", justifyContent: "flex-end", gap: "8px", marginTop: "18px" }}>
          {hygieneBand ? (
            <button
              type="button"
              onClick={() => void compact()}
              disabled={compactBusy}
              style={{ height: "34px", padding: "0 14px", borderRadius: "9px", color: "var(--status-amber)",
                border: "1px solid color-mix(in srgb, currentColor 24%, transparent)",
                background: "color-mix(in srgb, currentColor 10%, transparent)",
                cursor: compactBusy ? "default" : "pointer", fontWeight: 650, opacity: compactBusy ? 0.6 : 1 }}
            >
              {compactBusy ? t("contextSaving.compacting") : t("contextSaving.compactNow")}
            </button>
          ) : null}
          <button type="button" onClick={() => setOpen(false)} style={{ height: "34px", padding: "0 14px", borderRadius: "9px", border: "1px solid var(--panel-border)", background: "transparent", color: "var(--text-primary)", cursor: "pointer", fontWeight: 650 }}>{t("common.close")}</button>
        </div>
    </AgentStatusDialog>
  ) : null;

  return (
    <>
      <AgentStatusChip
        tone={hygieneBand ? "warning" : (native && native.status !== "ready") || restricted || (projectStatus === "unknown" && !latest) ? "muted" : "saving"} aria-expanded={open}
        onClick={handleOpen}
        title={native ? nativeLabel : chipTitle}
        aria-label={native ? nativeLabel : chipTitle}
        // 稳定契约：提示文字随语言变，端到端与无障碍都靠这两个属性认这个胶囊。
        data-testid="context-saving-chip"
        data-hygiene={hygiene?.state || "none"}
        >
        {native ? nativeLabel : chipLabel}
      </AgentStatusChip>
      {modal}
    </>
  );
}
