import React, { useContext, useEffect, useState } from "react";
import { useI18n } from "../../i18n";
import { SessionTypeIcon } from "../common/SessionTypeIcon";
import { RunSessionsContext, NodeSettingsContext } from "./NodeSettings";

type Preview = { name: string; text: string; updated_at: string };
type Candidate = { key: string; name: string; time?: string };

// Local rows are a fallback when the preview service is unavailable.
// Only the task-scoped response may add sessions beyond this run.
export function taskSessionCandidates(items: Candidate[], data: Record<string, Preview>, current: string | null | undefined, fallback: string) {
  const byKey = new Map(items.map(item => [item.key, item]));
  for (const [key, preview] of Object.entries(data)) {
    if (!byKey.has(key)) byKey.set(key, { key, name: preview.name || fallback });
  }
  if (current) byKey.delete(current);
  return [...byKey.values()];
}

export function sessionChoices(items: Candidate[], previews: Record<string, Preview>) {
  return items.map(item => {
    const preview = previews[item.key];
    const time = Date.parse(preview?.updated_at || item.time || "");
    return { ...item, name: preview?.name || item.name, text: preview?.text, time: Number.isFinite(time) ? time : 0 };
  }).sort((a, b) => b.time - a.time);
}

export function sessionTime(time: number, locale: string, today = new Date()) {
  const date = new Date(time);
  if (date.toDateString() === today.toDateString()) {
    return date.toLocaleTimeString(locale, { hour: "2-digit", minute: "2-digit", hourCycle: "h23" });
  }
  const yesterday = new Date(today);
  yesterday.setDate(today.getDate() - 1);
  if (date.toDateString() === yesterday.toDateString()) {
    return new Intl.RelativeTimeFormat(locale, { numeric: "auto" }).format(-1, "day");
  }
  return [date.getMonth() + 1, date.getDate()].map(n => String(n).padStart(2, "0")).join("/");
}

const row: React.CSSProperties = {
  border: 0, background: "transparent", display: "flex", alignItems: "center", gap: 8,
  color: "inherit", padding: "8px 10px", fontSize: 13, cursor: "pointer", textAlign: "left",
};
const separator = "1px solid color-mix(in srgb, var(--accent-color) 14%, transparent)";
const quiet = { color: "var(--text-secondary)", fontSize: 12 };

export function NodeSessionMenu({ choosing, items, current, busy, onChoose, onNew, onOpen, onBind }: {
  choosing: boolean;
  items: Candidate[];
  current?: string | null;
  busy: boolean;
  onChoose: (value: boolean) => void;
  onNew: () => void;
  onOpen?: (key: string) => void;
  onBind: (key: string, name: string) => void;
}) {
  const { t, locale } = useI18n();
  const { previews } = useContext(NodeSettingsContext);
  const [data, setData] = useState<Record<string, Preview>>({});
  const [state, setState] = useState<"loading" | "ready" | "failed">("ready");
  const sessions = useContext(RunSessionsContext);
  const candidates = taskSessionCandidates(items, data, current, t("task.runView.openSession"));
  const hasItems = candidates.length > 0;
  useEffect(() => {
    if (!choosing || !previews) return;
    let active = true;
    setData({});
    setState("loading");
    previews().then(result => {
      if (!active) return;
      setData(result);
      setState("ready");
    }, () => { if (active) setState("failed"); });
    return () => { active = false; };
  }, [choosing, previews]);

  return <div data-testid="node-session-menu" style={{ display: "grid", gridTemplateColumns: "minmax(0,1fr)",
    background: "color-mix(in srgb, var(--accent-color) 6%, transparent)", borderRadius: 8,
    overflow: "hidden" }}>
    {!choosing ? <>
      <button type="button" disabled={busy} style={row} data-testid="new-node-session" onClick={onNew}>
        <span aria-hidden="true" style={{ color: "var(--accent-color)" }}>＋</span>{t("task.runView.newSession")}
      </button>
      <button type="button" disabled={busy} style={{ ...row, borderTop: separator }} onClick={() => onChoose(true)}>
        <span aria-hidden="true" style={{ color: "var(--accent-color)" }}>☷</span>{t("task.runView.selectSession")}<span style={{ marginLeft: "auto" }}>›</span>
      </button>
    </> : <>
      <button type="button" disabled={busy} style={{ ...row, color: "var(--accent-color)" }} onClick={() => onChoose(false)}>
        ‹ {t("task.runView.selectSession")}
      </button>
      <div style={{ maxHeight: 250, overflowY: "auto" }}>
        {(!hasItems || state !== "ready") && <div style={{ ...quiet, padding: 10 }}>
          {t(state === "ready" ? "task.runView.noOtherSessions" : state === "loading" ? "common.loading" : "common.loadingFailed")}
        </div>}
        {state !== "loading" && sessionChoices(candidates, data).map(({ key, name, time, text }) =>
          <div key={key} style={{ display: "flex", alignItems: "flex-start", borderTop: separator }}>
            <button type="button" title={t("task.runView.openSession")} aria-label={t("task.runView.openSession") + " " + name}
              style={{ ...row, padding: "11px 7px 11px 10px", color: "var(--accent-color)" }}
              disabled={!onOpen || busy} onClick={() => onOpen?.(key)}>
              <SessionTypeIcon type="task" color="var(--accent-color)" agent={sessions[key]?.agent || ""} />
            </button>
            <button type="button" disabled={busy} style={{ ...row, display: "block", flex: 1, minWidth: 0, paddingLeft: 0 }}
              onClick={() => onBind(key, name)}>
              <span style={{ display: "flex", gap: 6, justifyContent: "space-between", alignItems: "baseline" }}>
                <span style={{ fontWeight: 600, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>{name}</span>
                {!!time && <time style={{ ...quiet, flexShrink: 0 }} title={new Date(time).toLocaleString()}>
                  {sessionTime(time, locale)}
                </time>}
              </span>
              <span style={{ ...quiet, display: "-webkit-box", WebkitLineClamp: 2, WebkitBoxOrient: "vertical",
                marginTop: 4, lineHeight: 1.5, overflow: "hidden", overflowWrap: "anywhere" }}>
                {text || t("task.runView.noPreview")}
              </span>
            </button>
          </div>)}
      </div>
    </>}
  </div>;
}
