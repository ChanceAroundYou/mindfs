import React, { useEffect, useId, useState } from "react";
import { createPortal } from "react-dom";
import type { I18nContextValue, MessageKey } from "../../i18n/index";
import { useControlSync } from "../../app/ControlSyncProvider";
import {
  changeFontSize,
  DEFAULT_FONT_SIZE_PREFERENCES,
  FONT_SIZE_MAX,
  FONT_SIZE_MIN,
  type FontSizePreferences,
  type FontSizeRegion,
} from "../../shared/fontSize";
import { formatSendShortcut, type SendShortcut } from "../../shared/sendShortcut";
import { AccountPanel } from "../account/AccountPanel";
import { NodeManagerPanel } from "../account/NodeManagerPanel";
import { IconButton } from "../common/Button";
import { ControlModeMenuSection } from "../file/ControlModeMenuSection";
import { AboutSettingsSection } from "../file/FileTreeAboutDialog";
import { FileTreeIdleReleasePopover } from "../file/FileTreeIdleReleasePopover";
import { FileTreeSendShortcutPopover } from "../file/FileTreeSendShortcutPopover";
import { FileTreeSessionNamingPopover } from "../file/FileTreeSessionNamingPopover";
import { NotificationMenuItem } from "../file/NotificationMenuItem";
import { AgentSettingsSection } from "./AgentSettingsSection";
import "./SettingsPage.css";

type SettingsSection = "account" | "control" | "notifications" | "display" | "files" | "sessions" | "agent" | "nodes" | "about";

type SettingsPageProps = {
  t: I18nContextValue["t"];
  ctx?: Record<string, any>;
  isNativeApp?: boolean;
  fontSizePreferences?: FontSizePreferences;
  onFontSizePreferencesChange?: (preferences: FontSizePreferences) => void;
  gitDiffSideBySide?: boolean;
  onGitDiffSideBySideChange?: (enabled: boolean) => void;
  showEnterKeySendOption?: boolean;
  enterKeySends?: boolean;
  onEnterKeySendsChange?: (enabled: boolean) => void;
  showSendShortcutOption?: boolean;
  sendShortcut?: SendShortcut | null;
  sendShortcutDraft?: SendShortcut | null;
  setSendShortcutDraft?: (shortcut: SendShortcut | null) => void;
  sendShortcutError?: string;
  setSendShortcutError?: (error: string) => void;
  shortcutFromKeyboardEvent?: (event: KeyboardEvent) => SendShortcut | null;
  saveSendShortcut?: () => void;
  newProjectMetaLocation?: "home" | "project";
  newProjectMetaLocationBusy?: boolean;
  toggleNewProjectMetaLocation?: () => void | Promise<void>;
  loadSessionNaming?: () => void;
  sessionNamingAgent?: string;
  sessionNamingModel?: string;
  sessionNamingAgents?: unknown[];
  sessionNamingBusy?: boolean;
  sessionNamingDisabled?: boolean;
  sessionNamingError?: string;
  setSessionNamingAgent?: (agent: string) => void;
  setSessionNamingModel?: (model: string) => void;
  setSessionNamingDisabled?: (disabled: boolean) => void;
  setSessionNamingOpen?: (open: boolean) => void;
  saveSessionNaming?: () => void;
  loadIdleSessionResourceRelease?: () => void;
  idleReleaseHours?: string;
  idleReleaseBusy?: boolean;
  idleReleaseError?: string;
  setIdleReleaseHours?: (hours: string) => void;
  setIdleReleaseOpen?: (open: boolean) => void;
  saveIdleSessionResourceRelease?: () => void;
  AgentSelector?: React.ComponentType<any>;
  agentConfigActionRowStyle?: React.CSSProperties;
  agentConfigSecondaryButtonStyle?: (busy?: boolean) => React.CSSProperties;
  agentConfigPrimaryButtonStyle?: (disabled?: boolean) => React.CSSProperties;
  rowStyle?: React.CSSProperties;
  initialSection?: SettingsSection;
  onClose: () => void;
};

const FONT_SIZE_ROWS: Array<{ region: FontSizeRegion; labelKey: MessageKey }> = [
  { region: "fileSidebar", labelKey: "fileTree.fontSizeFileSidebar" },
  { region: "main", labelKey: "fileTree.fontSizeMain" },
  { region: "sessionSidebar", labelKey: "fileTree.fontSizeSessionSidebar" },
];

function Icon({ path }: { path: React.ReactNode }) {
  return (
    <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      {path}
    </svg>
  );
}

const SECTION_ICONS: Record<SettingsSection, React.ReactNode> = {
  account: <Icon path={<><circle cx="12" cy="8" r="3.2" /><path d="M5 20c0-3.4 3.1-5.8 7-5.8s7 2.4 7 5.8" /></>} />,
  control: <Icon path={<><path d="M9 7H6a3 3 0 0 0 0 6h1" /><path d="M15 17h3a3 3 0 0 0 0-6h-1" /><path d="M8 12h8" /></>} />,
  notifications: <Icon path={<><path d="M18 9a6 6 0 1 0-12 0c0 5-2 6-2 6h16s-2-1-2-6" /><path d="M10 19a2 2 0 0 0 4 0" /></>} />,
  display: <Icon path={<><path d="M5 19 10 5h1l5 14" /><path d="M7 14h6" /><path d="M17 19V9" /></>} />,
  files: <Icon path={<><path d="M4 6.5A2.5 2.5 0 0 1 6.5 4H10l2 2h5.5A2.5 2.5 0 0 1 20 8.5v8A2.5 2.5 0 0 1 17.5 19h-11A2.5 2.5 0 0 1 4 16.5z" /><path d="M8 12h8M8 15h5" /></>} />,
  sessions: <Icon path={<><path d="M4 5h16v11H9l-5 4z" /><path d="M8 9h8M8 12h5" /></>} />,
  agent: <Icon path={<><rect x="4" y="7" width="16" height="12" rx="3" /><path d="M12 3v4" /><circle cx="9" cy="13" r="1" fill="currentColor" /><circle cx="15" cy="13" r="1" fill="currentColor" /><path d="M9 17h6" /></>} />,
  nodes: <Icon path={<><rect x="3" y="4" width="18" height="6" rx="2" /><rect x="3" y="14" width="18" height="6" rx="2" /><path d="M7 7h.01M7 17h.01" /></>} />,
  about: <Icon path={<><circle cx="12" cy="12" r="8.5" /><path d="M12 11v5" /><circle cx="12" cy="8" r=".6" fill="currentColor" /></>} />,
};

const SECTION_LABEL_KEYS: Record<SettingsSection, MessageKey> = {
  account: "settings.account",
  control: "settings.control",
  notifications: "settings.notifications",
  display: "settings.display",
  files: "settings.filesInput",
  sessions: "settings.sessions",
  agent: "settings.agent",
  nodes: "settings.nodes",
  about: "settings.about",
};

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

function SubsectionTitle({ title }: { title: string }) {
  return <div className="settings-subsection-title">{title}</div>;
}

export function SettingsPage({
  t,
  ctx,
  isNativeApp = false,
  fontSizePreferences,
  onFontSizePreferencesChange,
  gitDiffSideBySide = false,
  onGitDiffSideBySideChange,
  showEnterKeySendOption = false,
  enterKeySends = false,
  onEnterKeySendsChange,
  showSendShortcutOption = false,
  sendShortcut = null,
  sendShortcutDraft = null,
  setSendShortcutDraft,
  sendShortcutError = "",
  setSendShortcutError,
  shortcutFromKeyboardEvent,
  saveSendShortcut,
  newProjectMetaLocation = "project",
  newProjectMetaLocationBusy = false,
  toggleNewProjectMetaLocation,
  loadSessionNaming,
  sessionNamingAgent = "",
  sessionNamingModel = "",
  sessionNamingAgents = [],
  sessionNamingBusy = false,
  sessionNamingDisabled = false,
  sessionNamingError = "",
  setSessionNamingAgent,
  setSessionNamingModel,
  setSessionNamingDisabled,
  setSessionNamingOpen,
  saveSessionNaming,
  loadIdleSessionResourceRelease,
  idleReleaseHours = "",
  idleReleaseBusy = false,
  idleReleaseError = "",
  setIdleReleaseHours,
  setIdleReleaseOpen,
  saveIdleSessionResourceRelease,
  AgentSelector,
  agentConfigActionRowStyle,
  agentConfigSecondaryButtonStyle,
  agentConfigPrimaryButtonStyle,
  rowStyle,
  initialSection,
  onClose,
}: SettingsPageProps) {
  // 没有控制面能力时不显示该分区；ControlModeMenuSection 本身也会返回 null。
  const control = useControlSync();
  const showControl = Boolean(control?.enabled && control.banner);
  const sections: SettingsSection[] = [
    "account",
    ...(showControl ? (["control"] as SettingsSection[]) : []),
    "notifications",
    "display",
    "files",
    "sessions",
    "agent",
    "nodes",
    "about",
  ];
  const [section, setSection] = useState<SettingsSection>(initialSection ?? "account");
  const activeSection = sections.includes(section) ? section : sections[0];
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

  useEffect(() => {
    if (activeSection !== "sessions") return;
    loadSessionNaming?.();
    loadIdleSessionResourceRelease?.();
  }, [activeSection, loadSessionNaming, loadIdleSessionResourceRelease]);

  useEffect(() => {
    if (activeSection !== "files") return;
    setSendShortcutDraft?.(sendShortcut);
    setSendShortcutError?.("");
  }, [activeSection, sendShortcut, setSendShortcutDraft, setSendShortcutError]);

  const changeMetaLocation = (next: "home" | "project") => {
    if (newProjectMetaLocationBusy || next === newProjectMetaLocation) return;
    void toggleNewProjectMetaLocation?.();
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
            {sections.map((item) => (
              <button
                key={item}
                type="button"
                className={`settings-nav-item${activeSection === item ? " is-active" : ""}`}
                aria-current={activeSection === item ? "page" : undefined}
                onClick={() => setSection(item)}
              >
                {SECTION_ICONS[item]}
                <span>{t(SECTION_LABEL_KEYS[item])}</span>
              </button>
            ))}
          </nav>

          <div className="settings-page__content">
            {activeSection === "account" ? (
              <div className="settings-section">
                <SectionTitle title={t("settings.account")} description={t("settings.accountDescription")} />
                <AccountPanel onClose={() => {}} embedded />
              </div>
            ) : null}

            {activeSection === "control" ? (
              <div className="settings-section">
                <SectionTitle title={t("settings.control")} description={t("settings.controlDescription")} />
                <ControlModeMenuSection embedded />
              </div>
            ) : null}

            {activeSection === "notifications" ? (
              <div className="settings-section">
                <SectionTitle title={t("settings.notifications")} description={t("settings.notificationDescription")} />
                <NotificationMenuItem showPush={!isNativeApp} embedded />
              </div>
            ) : null}

            {activeSection === "display" ? (
              <div className="settings-section">
                <SectionTitle title={t("settings.display")} description={t("settings.fontSizeDescription")} />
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
            ) : null}

            {activeSection === "files" ? (
              <div className="settings-section">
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
                    <>
                      <SubsectionTitle title={t("fileTree.sendShortcut")} />
                      <FileTreeSendShortcutPopover
                        embedded
                        sendShortcutDraft={sendShortcutDraft}
                        sendShortcutError={sendShortcutError}
                        setSendShortcutDraft={setSendShortcutDraft}
                        setSendShortcutError={setSendShortcutError}
                        shortcutFromKeyboardEvent={shortcutFromKeyboardEvent}
                        formatSendShortcut={formatSendShortcut}
                        saveSendShortcut={saveSendShortcut}
                        t={t}
                        agentConfigActionRowStyle={agentConfigActionRowStyle}
                        agentConfigSecondaryButtonStyle={agentConfigSecondaryButtonStyle}
                        agentConfigPrimaryButtonStyle={agentConfigPrimaryButtonStyle}
                      />
                    </>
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
            ) : null}

            {activeSection === "sessions" ? (
              <div className="settings-section">
                <SectionTitle title={t("settings.sessions")} description={t("settings.sessionsDescription")} />
                <SubsectionTitle title={t("sessionNaming.title")} />
                {AgentSelector ? (
                  <FileTreeSessionNamingPopover
                    embedded
                    sessionNamingAgent={sessionNamingAgent}
                    sessionNamingModel={sessionNamingModel}
                    sessionNamingAgents={sessionNamingAgents}
                    sessionNamingBusy={sessionNamingBusy}
                    sessionNamingDisabled={sessionNamingDisabled}
                    sessionNamingError={sessionNamingError}
                    sessionNamingOpen
                    setSessionNamingAgent={setSessionNamingAgent}
                    setSessionNamingModel={setSessionNamingModel}
                    setSessionNamingDisabled={setSessionNamingDisabled}
                    setSessionNamingOpen={setSessionNamingOpen}
                    saveSessionNaming={saveSessionNaming}
                    t={t}
                    AgentSelector={AgentSelector}
                    agentConfigActionRowStyle={agentConfigActionRowStyle}
                    agentConfigSecondaryButtonStyle={agentConfigSecondaryButtonStyle}
                    agentConfigPrimaryButtonStyle={agentConfigPrimaryButtonStyle}
                  />
                ) : null}
                <div className="settings-divider" />
                <SubsectionTitle title={t("idleSessionResourceRelease.title")} />
                <FileTreeIdleReleasePopover
                  embedded
                  open
                  hours={idleReleaseHours}
                  busy={idleReleaseBusy}
                  error={idleReleaseError}
                  setHours={setIdleReleaseHours}
                  close={() => setIdleReleaseOpen?.(false)}
                  save={saveIdleSessionResourceRelease}
                  t={t}
                  rowStyle={rowStyle}
                  secondaryStyle={agentConfigSecondaryButtonStyle}
                  primaryStyle={agentConfigPrimaryButtonStyle}
                />
              </div>
            ) : null}

            {activeSection === "agent" ? (
              <div className="settings-section">
                <SectionTitle title={t("settings.agent")} description={t("settings.agentDescription")} />
                {ctx ? <AgentSettingsSection ctx={ctx} t={t} onClose={onClose} /> : null}
              </div>
            ) : null}

            {activeSection === "nodes" ? (
              <div className="settings-section">
                <SectionTitle title={t("settings.nodes")} description={t("settings.nodesDescription")} />
                <NodeManagerPanel embedded onClose={() => {}} onRefreshAll={ctx?.onNodeManagerRefresh} />
              </div>
            ) : null}

            {activeSection === "about" ? (
              <div className="settings-section">
                <SectionTitle title={t("settings.about")} description={t("settings.aboutDescription")} />
                <AboutSettingsSection isNativeApp={isNativeApp} />
              </div>
            ) : null}
          </div>
        </div>
      </section>
    </div>,
    document.body,
  );
}