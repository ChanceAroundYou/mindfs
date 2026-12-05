import { useEffect, useMemo, useRef, useState } from "react";
import { useI18n } from "../../i18n/index";
import {
  fetchAntigravityQuota,
  type AntigravityQuotaStatus,
} from "../../services/antigravityQuota";
import {
  formatClockTime,
  formatRemaining,
  formatRemainingDetailed,
  formatResetMoment,
  remainingPercent,
} from "./quotaFormat";

const FOCUS_REFRESH_MAX_AGE_MS = 60_000;

export type AntigravityQuotaIndicatorProps = {
  agent: string;
  refreshToken?: number;
  nodeId?: string;
};

/** One row in the details panel and the chip: a window of one model bucket. */
export type AntigravityQuotaRow = {
  key: string;
  bucket: string;
  windowId: string;
  label: string;
  remaining: number | null;
  /** 胶囊里的重置提示：5 小时窗是「HH:MM」，周限是「Ad Bh」。 */
  resetText: string;
  /** 详情里的精确重置时刻（到分钟；跨天时带日期）。 */
  resetAtText: string;
  /** 详情里距现在还有多久（到分钟）。 */
  resetInText: string;
};

/**
 * Chip shows one window: the one with the least remaining, so users see which
 * quota they will hit first. Ties keep the upstream bucket/window order.
 */
export function pickTightestQuota(rows: AntigravityQuotaRow[]): AntigravityQuotaRow | null {
  let best: AntigravityQuotaRow | null = null;
  for (const row of rows) {
    if (row.remaining === null) continue;
    if (best === null || (best.remaining !== null && row.remaining < best.remaining)) best = row;
  }
  return best ?? rows[0] ?? null;
}


export function useAntigravityQuota({
  agent,
  refreshToken = 0,
  nodeId,
}: AntigravityQuotaIndicatorProps) {
  const { t } = useI18n();
  const [status, setStatus] = useState<AntigravityQuotaStatus | null>(null);
  const [loading, setLoading] = useState(false);
  const [detailsOpen, setDetailsOpen] = useState(false);
  const [error, setError] = useState("");
  const [nowMs, setNowMs] = useState(() => Date.now());
  const requestRef = useRef(0);
  const activeRequestsRef = useRef(0);
  const lastSuccessfulFetchAtRef = useRef(0);

  const refresh = async () => {
    if (agent !== "antigravity") return;
    const request = ++requestRef.current;
    activeRequestsRef.current += 1;
    setLoading(true);
    setError("");
    try {
      const next = await fetchAntigravityQuota(agent, nodeId);
      if (request !== requestRef.current) return;
      lastSuccessfulFetchAtRef.current = Date.now();
      setStatus(next);
    } catch (err) {
      if (request !== requestRef.current) return;
      setError(String((err as Error)?.message || t("antigravityQuota.loadFailed")));
      setStatus(null);
    } finally {
      activeRequestsRef.current = Math.max(0, activeRequestsRef.current - 1);
      if (request === requestRef.current) setLoading(false);
    }
  };

  useEffect(() => {
    if (agent !== "antigravity") {
      requestRef.current += 1;
      lastSuccessfulFetchAtRef.current = 0;
      setStatus(null);
      setError("");
      setDetailsOpen(false);
      return;
    }
    void refresh();
    // Message-done and focus-based refreshes are additional triggers.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [agent, refreshToken, nodeId]);

  useEffect(() => {
    if (agent !== "antigravity") return;
    const onFocus = () => {
      const age = Date.now() - lastSuccessfulFetchAtRef.current;
      if (age < FOCUS_REFRESH_MAX_AGE_MS || activeRequestsRef.current > 0) return;
      void refresh();
    };
    window.addEventListener("focus", onFocus);
    return () => window.removeEventListener("focus", onFocus);
    // The listener is rebound when the selected agent changes.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [agent]);

  useEffect(() => {
    if (!detailsOpen) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape") setDetailsOpen(false);
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [detailsOpen]);

  useEffect(() => {
    const timer = window.setInterval(() => setNowMs(Date.now()), 60_000);
    return () => window.clearInterval(timer);
  }, []);

  const rows = useMemo<AntigravityQuotaRow[]>(() => {
    const views: AntigravityQuotaRow[] = [];
    for (const bucket of status?.buckets ?? []) {
      for (const window of bucket.windows) {
        let resetText = "";
        let resetAtText = "";
        let resetInText = "";
        if (window.resets_at) {
          if (window.id === "five_hour") {
            resetText = t("codexLimit.resetAtTime", { time: formatClockTime(window.resets_at) });
          } else {
            const { days, hours } = formatRemaining(window.resets_at, nowMs);
            resetText = t("codexLimit.resetInRemaining", { days, hours });
          }
          resetAtText = t("codexLimit.resetAtTime", { time: formatResetMoment(window.resets_at, nowMs) });
          const { days, hours, minutes } = formatRemainingDetailed(window.resets_at, nowMs);
          resetInText =
            days > 0
              ? t("codexLimit.resetInDetailedDays", { days, hours, minutes })
              : t("codexLimit.resetInDetailedHours", { hours, minutes });
        }
        views.push({
          key: `${bucket.name}/${window.id}`,
          bucket: bucket.name,
          windowId: window.id,
          label:
            window.id === "weekly"
              ? t("codexLimit.weekly")
              : window.id === "five_hour"
                ? t("codexLimit.fiveHour")
                : window.label || window.id,
          remaining: remainingPercent(window),
          resetText,
          resetAtText,
          resetInText,
        });
      }
    }
    return views;
  }, [status, t, nowMs]);

  const tightest = useMemo(() => pickTightestQuota(rows), [rows]);

  return {
    status,
    loading,
    error,
    rows,
    tightest,
    detailsOpen,
    setDetailsOpen,
  };
}