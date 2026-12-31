import React, { useRef, useState } from "react";
import { useI18n } from "../../i18n";

type Key = { key: string; keyCode?: number; isComposing?: boolean; metaKey?: boolean; ctrlKey?: boolean };

export function editKeyAction(event: Key, multiline = false) {
  if (event.isComposing || event.keyCode === 229) return;
  if (event.key === "Escape") return "cancel";
  if (event.key === "Enter" && (!multiline || event.ctrlKey || event.metaKey)) return "save";
}

type Actions = {
  busy?: boolean;
  disabled?: boolean;
  accentColor?: string;
  onSave: () => unknown;
  onCancel: () => void;
};

export function EditActions({ busy, disabled, accentColor, onSave, onCancel }: Actions) {
  const { t } = useI18n();
  return <span style={{ display: "inline-flex", flexShrink: 0, gap: 2 }}>
    {[true, false].map(save => {
      const label = t(save ? "common.confirm" : "common.cancel");
      return <button key={label} type="button" aria-label={label} title={label}
        disabled={busy || (save && disabled)}
        onMouseDown={e => e.preventDefault()}
        onClick={e => { e.stopPropagation(); if (save) void onSave(); else onCancel(); }}
        style={{ display: "grid", placeItems: "center", width: 26, height: 28, padding: 0,
          border: 0, background: "transparent", cursor: "pointer",
          color: save ? accentColor || "var(--accent-color)" : "var(--text-secondary)" }}>
        <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor"
          strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
          <path d={save ? "M4 12l5 5L20 6" : "M6 6l12 12M18 6L6 18"} />
        </svg>
      </button>;
    })}
  </span>;
}

export const editorStyle: React.CSSProperties = {
  minWidth: 0, flex: 1, boxSizing: "border-box", padding: "3px 7px",
  fontFamily: "inherit", fontSize: 13, lineHeight: 1.5, fontWeight: 500,
  color: "inherit", background: "transparent", borderRadius: 6,
  border: "1px solid var(--accent-color)",
};

// The owner decides how editing starts (menu or pencil) and when a save succeeds.
export function InlineEditor({ value, onChange, label, inputRef, busy, disabled, accentColor, onSave, onCancel }: Actions & {
  value: string;
  onChange: (value: string) => void;
  label: string;
  inputRef?: React.RefObject<HTMLInputElement | null>;
}) {
  const focused = useRef(false);
  const composing = useRef(false);
  const pending = useRef(false);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");
  const blocked = busy || saving;
  const invalid = disabled || !value.trim();
  const save = async () => {
    if (pending.current || blocked || invalid) return;
    pending.current = true;
    setSaving(true);
    setError("");
    try {
      await onSave();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      pending.current = false;
      setSaving(false);
    }
  };
  return <span style={{ display: "inline-flex", alignItems: "center", minWidth: 0, flex: 1, gap: 3, flexWrap: "wrap" }}
    onClick={e => e.stopPropagation()} onKeyDown={e => e.stopPropagation()}>
    <input autoFocus ref={inputRef} aria-label={label} value={value} disabled={blocked}
      onFocus={e => { if (!focused.current) e.currentTarget.select(); focused.current = true; }} onChange={e => onChange(e.target.value)}
      onCompositionStart={() => { composing.current = true; }}
      onCompositionEnd={() => { composing.current = false; }}
      onKeyDown={e => {
        if (blocked || composing.current) return;
        const action = editKeyAction(e.nativeEvent);
        if (!action) return;
        e.preventDefault();
        if (action === "save") void save();
        else onCancel();
      }} style={{ ...editorStyle, ...(accentColor && { borderColor: accentColor }) }} />
    <EditActions busy={blocked} disabled={invalid} accentColor={accentColor} onSave={save} onCancel={onCancel} />
    {error && <span role="alert" style={{ flexBasis: "100%", whiteSpace: "normal", fontSize: 12 }}>{error}</span>}
  </span>;
}
