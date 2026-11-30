import React from "react";
import type { I18nContextValue, Locale } from "../../i18n/index";
import type { AppearanceMode } from "../../shared/appearanceTypes";
import { APPEARANCE_OPTIONS, LOCALE_OPTIONS } from "./fileTreeMenuOptions";
import { fileTreeMenuButtonStyle, ChevronRight } from "./icons";

type FileTreeSettingsMenuProps = {
  t: I18nContextValue["t"];
  locale: Locale;
  setLocale: (locale: Locale) => void;
  appearanceMode: AppearanceMode;
  changeAppearanceMode: (mode: AppearanceMode) => void;
  onOpenSettings: () => void;
  onCloseMenu: () => void;
};

const QUICK_APPEARANCE_MODES: AppearanceMode[] = ["light", "dark", "system"];

function SettingsIcon() {
  return (
    <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.9" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <circle cx="12" cy="12" r="3" />
      <path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 0 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 0 1-4 0v-.09a1.65 1.65 0 0 0-1.08-1.51 1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 0 1-2.83-2.83l.06-.06A1.65 1.65 0 0 0 4.6 15a1.65 1.65 0 0 0-1.51-1H3a2 2 0 0 1 0-4h.09A1.65 1.65 0 0 0 4.6 8.91a1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 0 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33H9a1.65 1.65 0 0 0 1-1.51V3a2 2 0 0 1 4 0v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 0 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82V9a1.65 1.65 0 0 0 1.51 1H21a2 2 0 0 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1z" />
    </svg>
  );
}

export function FileTreeSettingsMenu({
  t,
  locale,
  setLocale,
  appearanceMode,
  changeAppearanceMode,
  onOpenSettings,
  onCloseMenu,
}: FileTreeSettingsMenuProps) {
  const appearanceLabel = t(
    APPEARANCE_OPTIONS.find((option) => option.value === appearanceMode)?.labelKey || "appearance.system",
  );

  return (
    <div className="settings-quick">
      <div className="settings-quick__label">
        <span>{t("settings.quick")}</span>
        <span className="settings-quick__current">{appearanceLabel}</span>
      </div>
      <div className="settings-quick__row" role="group" aria-label={t("appearance.title")}>
        {QUICK_APPEARANCE_MODES.map((mode) => {
          const option = APPEARANCE_OPTIONS.find((item) => item.value === mode);
          if (!option) return null;
          const active = appearanceMode === mode;
          return (
            <button
              key={mode}
              type="button"
              aria-pressed={active}
              className={`settings-quick__item${active ? " is-active" : ""}`}
              onClick={() => {
                changeAppearanceMode(mode);
                onCloseMenu();
              }}
            >
              {t(option.labelKey)}
            </button>
          );
        })}
      </div>
      <div className="settings-quick__row" role="group" aria-label={t("locale.language")}>
        {LOCALE_OPTIONS.map((option) => {
          const active = locale === option.value;
          return (
            <button
              key={option.value}
              type="button"
              aria-pressed={active}
              className={`settings-quick__item${active ? " is-active" : ""}`}
              onClick={() => {
                setLocale(option.value);
                onCloseMenu();
              }}
            >
              {t(option.labelKey)}
            </button>
          );
        })}
      </div>
      <div style={{ height: "1px", background: "var(--border-color)", margin: "6px 4px" }} />
      <button
        type="button"
        onClick={() => {
          onCloseMenu();
          onOpenSettings();
        }}
        style={fileTreeMenuButtonStyle}
      >
        <SettingsIcon />
        <span style={{ flex: 1 }}>{t("settings.all")}</span>
        <ChevronRight isOpen={false} />
      </button>
    </div>
  );
}