import React, { useEffect, useId, useState } from "react";
import { createPortal } from "react-dom";
import type { I18nContextValue, Locale, MessageKey } from "../../i18n/index";
import type { AppearanceMode } from "../../shared/appearanceTypes";
import { DIRECTORY_SORT_OPTIONS, type DirectorySortMode } from "../../shared/directorySort";
import {
  changeFontSize,
  DEFAULT_FONT_SIZE_PREFERENCES,
  FONT_SIZE_MAX,
  FONT_SIZE_MIN,
  type FontSizePreferences,
  type FontSizeRegion,
} from "../../shared/fontSize";
import { formatSendShortcut, type SendShortcut } from "../../shared/sendShortcut";
import { IconButton } from "../common/Button";
import { APPEARANCE_OPTIONS, DIRECTORY_SORT_LABEL_KEYS, LOCALE_OPTIONS } from "../file/fileTreeMenuOptions";
import "./SettingsPage.css";

type SettingsSection = "appearance" | "files";

type SettingsPageProps = {
  t: I18nContextValue["t"];
  locale: Locale;
  setLocale: (locale: Locale) => void;
  appearanceMode: AppearanceMode;
  changeAppearanceMode: (mode: AppearanceMode) => void;
  fontSizePreferences?: FontSizePreferences;
  onFontSizePreferencesChange?: (preferences: FontSizePreferences) => void;
  sortMode?: DirectorySortMode;
  onSortModeChange?: (mode: DirectorySortMode) => void;
  gitDiffSideBySide?: boolean;
  onGitDiffSideBySideChange?: (enabled: boolean) => void;
  showEnterKeySendOption?: boolean;
  enterKeySends?: boolean;
  onEnterKeySendsChange?: (enabled: boolean) => void;
  showSendShortcutOption?: boolean;
  sendShortcut?: SendShortcut | null;
  openSendShortcut?: () => void;
  newProjectMetaLocation?: "home" | "project";
  newProjectMetaLocationBusy?: boolean;
  toggleNewProjectMetaLocation?: () => void | Promise<void>;
  onClose: () => void;
};

const THEME_PREVIEWS: Record<AppearanceMode, { background: string; panel: string; accent: string }> = {
  dark: { background: "#020617", panel: "#111827", accent: "#60a5fa" },
  light: { background: "#f8fafc", panel: "#ffffff", accent: "#2563eb" },
  meadow: { background: "#fffbef", panel: "#ffffff", accent: "#b7791f" },
  moss: { background: "#eef3e7", panel: "#f8faf2", accent: "#4d7c0f" },
  system: { background: "linear-gradient(135deg, #f8fafc 0 50%, #020617 50% 100%)", panel: "#94a3b8", accent: "#64748b" },
};

const FONT_SIZE_ROWS: Array<{ region: FontSizeRegion; labelKey: MessageKey }> = [
  { region: "fileSidebar", labelKey: "fileTree.fontSizeFileSidebar" },
  { region: "main", labelKey: "fileTree.fontSizeMain" },
  { region: "sessionSidebar", labelKey: "fileTree.fontSizeSessionSidebar" },
];

function ThemeIcon() {
  return (
    <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <circle cx="12" cy="12" r="4" />
      <path d="M12 2v2M12 20v2M4.93 4.93l1.42 1.42M17.65 17.65l1.42 1.42M2 12h2M20 12h2M4.93 19.07l1.42-1.42M17.65 6.35l1.42-1.42" />
    </svg>
  );
}

function FilesIcon() {
  return (
    <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M4 5.5A2.5 2.5 0 0 1 6.5 3H10l2 2h5.5A2.5 2.5 0 0 1 20 7.5v9A2.5 2.5 0 0 1 17.5 19h-11A2.5 2.5 0 0 1 4 16.5z" />
      <path d="M8 12h8M8 15h5" />
    </svg>
  );
}

function CloseIcon() {
  return (
    <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" aria-hidden="true">
      <path d="M6 6l12 12M18 6L6 18" />
    </svg>
  );
}

function ToggleRow({
  label,
  checked,
  onChange,
  disabled,
}: {
  label: string;
  checked: boolean;
  onChange: (enabled: boolean) => void;
  disabled?: boolean;
}) {
  return (
    <div className="settings-row">
      <span className="settings-row__label">{label}</span>
      <button
        type="button"
        role="switch"
        aria-checked={checked}
        aria-label={label}
        disabled={disabled}
        className={`settings-switch${checked ? " is-on" : ""}`}
        onClick={() => onChange(!checked)}
      >
        <span className="settings-switch__knob" />
      </button>
    </div>
  );
}

function SectionTitle({ title, description }: { title: string; description?: string }) {
  return (
    <header className="settings-section__header">
      <h3>{title}</h3>
      {description ? <p>{description}</p> : null}
    </header>
  );
}

export function SettingsPage({
  t,
  locale,
  setLocale,
  appearanceMode,
  changeAppearanceMode,
  fontSizePreferences,
  onFontSizePreferencesChange,
  sortMode,
  onSortModeChange,
  gitDiffSideBySide = false,
  onGitDiffSideBySideChange,
  showEnterKeySendOption = false,
  enterKeySends = false,
  onEnterKeySendsChange,
  showSendShortcutOption = false,
  sendShortcut = null,
  openSendShortcut,
  newProjectMetaLocation = "project",
  newProjectMetaLocationBusy = false,
  toggleNewProjectMetaLocation,
  onClose,
}: SettingsPageProps) {
  const [section, setSection] = useState<SettingsSection>("appearance");
  const titleId = useId();
  const fontPrefs = fontSizePreferences ?? DEFAULT_FONT_SIZE_PREFERENCES;

  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== "Escape") return;
      event.preventDefault();
      onClose();
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [onClose]);

  useEffect(() => {
    const previousOverflow = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    return () => {
      document.body.style.overflow = previousOverflow;
    };
  }, []);

  const sortLabel = (mode: DirectorySortMode): string => {
    const key = DIRECTORY_SORT_LABEL_KEYS[mode];
    return key ? t(key) : t("directory.defaultSort");
  };

  const changeMetaLocation = (next: "home" | "project") => {
    if (newProjectMetaLocationBusy || next === newProjectMetaLocation) return;
    void toggleNewProjectMetaLocation?.();
  };

  const openShortcutSettings = () => {
    onClose();
    openSendShortcut?.();
  };

  return createPortal(
    <div
      className="settings-page-overlay"
      onMouseDown={(event) => {
        if (event.target === event.currentTarget) onClose();
      }}
    >
      <section
        className="settings-page"
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
      >
        <header className="settings-page__header">
          <div className="settings-page__heading">
            <h2 id={titleId}>{t("settings.title")}</h2>
            <p>{t("settings.subtitle")}</p>
          </div>
          <IconButton label={t("common.close")} icon={<CloseIcon />} onClick={onClose} />
        </header>

        <div className="settings-page__body">
          <nav className="settings-page__nav" aria-label={t("settings.navAria")}>
            <button
              type="button"
              className={`settings-nav-item${section === "appearance" ? " is-active" : ""}`}
              aria-current={section === "appearance" ? "page" : undefined}
              onClick={() => setSection("appearance")}
            >
              <ThemeIcon />
              <span>{t("settings.appearance")}</span>
            </button>
            <button
              type="button"
              className={`settings-nav-item${section === "files" ? " is-active" : ""}`}
              aria-current={section === "files" ? "page" : undefined}
              onClick={() => setSection("files")}
            >
              <FilesIcon />
              <span>{t("settings.filesInput")}</span>
            </button>
          </nav>

          <div className="settings-page__content">
            {section === "appearance" ? (
              <div className="settings-section">
                <SectionTitle title={t("appearance.title")} description={t("settings.themeDescription")} />
                <div className="settings-theme-grid" role="radiogroup" aria-label={t("appearance.title")}>
                  {APPEARANCE_OPTIONS.map((option) => {
                    const preview = THEME_PREVIEWS[option.value];
                    const active = appearanceMode === option.value;
                    return (
                      <button
                        key={option.value}
                        type="button"
                        role="radio"
                        aria-checked={active}
                        className={`settings-theme-card${active ? " is-active" : ""}`}
                        onClick={() => changeAppearanceMode(option.value)}
                      >
                        <span
                          className="settings-theme-card__preview"
                          style={{ background: preview.background }}
                          aria-hidden="true"
                        >
                          <span className="settings-theme-card__panel" style={{ background: preview.panel }} />
                          <span className="settings-theme-card__accent" style={{ background: preview.accent }} />
                        </span>
                        <span className="settings-theme-card__label">
                          {t(option.labelKey)}
                          {active ? <span className="settings-theme-card__check">✓</span> : null}
                        </span>
                      </button>
                    );
                  })}
                </div>

                <div className="settings-divider" />

                <SectionTitle title={t("locale.language")} description={t("settings.languageDescription")} />
                <div className="settings-segmented" role="radiogroup" aria-label={t("locale.language")}>
                  {LOCALE_OPTIONS.map((option) => (
                    <button
                      key={option.value}
                      type="button"
                      role="radio"
                      aria-checked={locale === option.value}
                      className={`settings-segmented__item${locale === option.value ? " is-active" : ""}`}
                      onClick={() => setLocale(option.value)}
                    >
                      {t(option.labelKey)}
                    </button>
                  ))}
                </div>

                <div className="settings-divider" />

                <SectionTitle title={t("fileTree.fontSize")} description={t("settings.fontSizeDescription")} />
                <div className="settings-font-list">
                  {FONT_SIZE_ROWS.map(({ region, labelKey }) => {
                    const label = t(labelKey);
                    const scale = fontPrefs[region] ?? 1;
                    return (
                      <div className="settings-row" key={region}>
                        <span className="settings-row__label">{label}</span>
                        <span className="settings-stepper">
                          <button
                            type="button"
                            aria-label={t("fileTree.fontSizeDecrease", { region: label })}
                            disabled={scale <= FONT_SIZE_MIN || !onFontSizePreferencesChange}
                            onClick={() => onFontSizePreferencesChange?.(changeFontSize(fontPrefs, region, -1))}
                          >
                            −
                          </button>
                          <span className="settings-stepper__value">{Math.round(scale * 100)}%</span>
                          <button
                            type="button"
                            aria-label={t("fileTree.fontSizeIncrease", { region: label })}
                            disabled={scale >= FONT_SIZE_MAX || !onFontSizePreferencesChange}
                            onClick={() => onFontSizePreferencesChange?.(changeFontSize(fontPrefs, region, 1))}
                          >
                            +
                          </button>
                        </span>
                      </div>
                    );
                  })}
                </div>
              </div>
            ) : (
              <div className="settings-section">
                <SectionTitle title={t("fileTree.globalSort")} description={t("settings.sortDescription")} />
                <div className="settings-option-grid" role="radiogroup" aria-label={t("fileTree.globalSort")}>
                  {DIRECTORY_SORT_OPTIONS.map((option) => {
                    const active = (sortMode ?? "name-asc") === option.value;
                    return (
                      <button
                        key={option.value}
                        type="button"
                        role="radio"
                        aria-checked={active}
                        className={`settings-option${active ? " is-active" : ""}`}
                        onClick={() => onSortModeChange?.(option.value)}
                      >
                        <span>{sortLabel(option.value)}</span>
                        {active ? <span className="settings-option__check">✓</span> : null}
                      </button>
                    );
                  })}
                </div>

                <div className="settings-divider" />

                <SectionTitle title={t("settings.filesDescription")} />
                <div className="settings-rows">
                  <ToggleRow
                    label={t("fileTree.sideBySideDiff")}
                    checked={gitDiffSideBySide}
                    disabled={!onGitDiffSideBySideChange}
                    onChange={(enabled) => onGitDiffSideBySideChange?.(enabled)}
                  />
                  {showEnterKeySendOption ? (
                    <ToggleRow
                      label={t("fileTree.enterKeySend")}
                      checked={enterKeySends}
                      disabled={!onEnterKeySendsChange}
                      onChange={(enabled) => onEnterKeySendsChange?.(enabled)}
                    />
                  ) : null}
                  {showSendShortcutOption ? (
                    <button type="button" className="settings-row settings-row--action" onClick={openShortcutSettings}>
                      <span className="settings-row__label">{t("fileTree.sendShortcut")}</span>
                      <span className="settings-row__value">
                        {sendShortcut ? formatSendShortcut(sendShortcut) : t("sendShortcut.notSet")}
                      </span>
                    </button>
                  ) : null}
                  <div className="settings-row">
                    <span className="settings-row__label">{t("fileTree.newProjectMetaLocation")}</span>
                    <span className="settings-segmented settings-segmented--compact" role="radiogroup" aria-label={t("fileTree.newProjectMetaLocation")}>
                      <button
                        type="button"
                        role="radio"
                        aria-checked={newProjectMetaLocation === "home"}
                        className={`settings-segmented__item${newProjectMetaLocation === "home" ? " is-active" : ""}`}
                        disabled={newProjectMetaLocationBusy}
                        onClick={() => changeMetaLocation("home")}
                      >
                        {t("fileTree.metaLocationHome")}
                      </button>
                      <button
                        type="button"
                        role="radio"
                        aria-checked={newProjectMetaLocation === "project"}
                        className={`settings-segmented__item${newProjectMetaLocation === "project" ? " is-active" : ""}`}
                        disabled={newProjectMetaLocationBusy}
                        onClick={() => changeMetaLocation("project")}
                      >
                        {t("fileTree.metaLocationProject")}
                      </button>
                    </span>
                  </div>
                </div>
              </div>
            )}
          </div>
        </div>
      </section>
    </div>,
    document.body,
  );
}