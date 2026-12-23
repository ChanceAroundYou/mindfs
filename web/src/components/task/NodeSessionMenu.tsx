import React, { useContext, useEffect, useState } from "react";
import { useI18n } from "../../i18n";
import { NodeSettingsContext } from "./NodeSettings";

type Preview = { name: string; text: string; updated_at: string };
type Candidate = { key: string; name: string; time?: string };

export function sessionChoices(items: Candidate[], previews: Record<string, Preview>) {
  return items.map(item => {
    const preview = previews[item.key];
    const time = Date.parse(preview?.updated_at || item.time || "");
    return { ...item, name: preview?.name || item.name, text: preview?.text, time: Number.isFinite(time) ? time : 0 };
  }).sort((a, b) => b.time - a.time);
}

const row: React.CSSProperties = {
  border: 0, background: "transparent", display: "flex", alignItems: "center", gap: 8,
  color: "inherit", padding: "8px 10px", fontSize: 13, cursor: "pointer", textAlign: "left",
};
const separator = "1px solid var(--border-color)";
const quiet = { color: "var(--text-secondary)", fontSize: 12 };

export function NodeSessionMenu({ choosing, items, busy, onChoose, onNew, onOpen, onBind }: {
  choosing: boolean;
  items: Candidate[];
  busy: boolean;
  onChoose: (value: boolean) => void;
  onNew: () => void;
  onOpen?: (key: string) => void;
  onBind: (key: string, name: string) => void;
}) {
  const { t } = useI18n();
  const { previews } = useContext(NodeSettingsContext);
  const [data, setData] = useState<Record<string, Preview>>({});
  const [state, setState] = useState<"loading" | "ready" | "failed">("ready");
  const hasItems = items.length > 0;
  useEffect(() => {
    if (!choosing || !previews || !hasItems) return;
    let active = true;
    setData({});
    setState("loading");
    previews().then(result => {
      if (!active) return;
      setData(result);
      setState("ready");
    }, () => { if (active) setState("failed"); });
    return () => { active = false; };
  }, [choosing, previews, hasItems]);

  return <div style={{ display: "grid", gridTemplateColumns: "minmax(0,1fr)", marginLeft: 8,
    background: "color-mix(in srgb, var(--accent-color) 4%, transparent)", borderRadius: 8,
    border: separator, overflow: "hidden" }}>
    {!choosing ? <>
      <button type="button" disabled={busy} style={row} data-testid="new-node-session" onClick={onNew}>
        <span aria-hidden="true">＋</span>{t("task.runView.newSession")}
      </button>
      <button type="button" disabled={busy} style={{ ...row, borderTop: separator }} onClick={() => onChoose(true)}>
        <span aria-hidden="true">☷</span>{t("task.runView.selectSession")}<span style={{ marginLeft: "auto" }}>›</span>
      </button>
    </> : <>
      <button type="button" disabled={busy} style={{ ...row, color: "var(--accent-color)" }} onClick={() => onChoose(false)}>
        ‹ {t("task.runView.selectSession")}
      </button>
      <div style={{ maxHeight: 250, overflowY: "auto" }}>
        {(!hasItems || state !== "ready") && <div style={{ ...quiet, padding: 10 }}>
          {t(!hasItems ? "task.runView.noOtherSessions" : state === "loading" ? "common.loading" : "common.loadingFailed")}
        </div>}
        {state !== "loading" && sessionChoices(items, data).map(({ key, name, time, text }) =>
          <div key={key} style={{ display: "flex", alignItems: "flex-start", borderTop: separator }}>
            <button type="button" title={t("task.runView.openSession")} aria-label={t("task.runView.openSession") + " " + name}
              style={{ ...row, padding: "11px 7px 11px 10px", color: "var(--accent-color)" }}
              disabled={!onOpen || busy} onClick={() => onOpen?.(key)}>
              <svg width="15" height="15" fill="none" stroke="currentColor" strokeWidth="1.6" viewBox="0 0 20 20">
                <path d="M8 4H3v13h13v-5M10 3h7v7M17 3l-9 9"/>
              </svg>
            </button>
            <button type="button" disabled={busy} style={{ ...row, display: "block", flex: 1, minWidth: 0, paddingLeft: 0 }}
              onClick={() => onBind(key, name)}>
              <span style={{ display: "flex", gap: 6, justifyContent: "space-between", alignItems: "baseline" }}>
                <span style={{ fontWeight: 600, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>{name}</span>
                {!!time && <time style={{ ...quiet, flexShrink: 0 }} title={new Date(time).toLocaleString()}>
                  {new Date(time).toLocaleString(undefined, { month: "numeric", day: "numeric", hour: "2-digit", minute: "2-digit" })}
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
