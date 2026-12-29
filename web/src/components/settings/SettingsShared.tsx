import type { ReactNode } from "react";

export function ToggleRow({ label, checked, onChange, disabled }: {
  label: string;
  checked: boolean;
  onChange: (enabled: boolean) => void;
  disabled?: boolean;
}) {
  return <div className="settings-row">
    <span className="settings-row__label">{label}</span>
    <button type="button" role="switch" aria-checked={checked} aria-label={label} disabled={disabled}
      className={`settings-switch${checked ? " is-on" : ""}`} onClick={() => onChange(!checked)}>
      <span className="settings-switch__knob" />
    </button>
  </div>;
}

export function SectionTitle({ title, description }: { title: string; description?: ReactNode }) {
  return <header className="settings-section__header">
    <h3>{title}</h3>
    {description ? <p>{description}</p> : null}
  </header>;
}
