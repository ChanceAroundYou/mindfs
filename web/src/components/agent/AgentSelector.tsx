import { projectAccentStyle } from "../../shared/styles";
import { ComposerAccent } from "../../layout/ComposerAccent";
import React from "react";
import { AgentSelectorTrigger } from "./AgentSelectorTrigger";
import { AgentSelectorErrorBanner } from "./AgentSelectorErrorBanner";
import { AgentSelectorMenuHeader } from "./AgentSelectorMenuHeader";
import {
  AGENT_MENU_MAX_BODY_HEIGHT,
  AgentMenuPortal,
  ModelMenuItem,
  SectionHeader,
  sectionItemStyle,
} from "./AgentSelectorParts";
import { hasAgentOptions, parseAgentErrorMessage } from "./agentSelectorUtils";
import { useAgentSelector } from "./useAgentSelector";
import type { AgentSelectorProps } from "./useAgentSelector";

export function AgentSelector(props: AgentSelectorProps & { showModelLabel?: boolean; queuedSelection?: { label: string; cancel: () => void } }) {
  const accent = React.useContext(ComposerAccent);
  const {
    showModelLabel,
    queuedSelection,
    projectEffort = false,
    lockModel = false,
    compact = false,
    showChevron = false,
    ...rest
  } = props;

  const {
    isOpen,
    setIsOpen,
    submenuAgentStatus,
    errorAgentStatus,
    submenuModels,
    submenuSelectedModel,
    submenuEfforts,
    submenuModes,
    displayedMode,
    submenuSupportsEffort,
    submenuSupportsServiceTier,
    submenuSupportsLongContext,
    longContextEnabled,
    displayedEffort,
    fastModeEnabled,
    buttonTitle,
    menuHorizontalOffset,
    viewportMenuPosition,
    dropdownRef,
    menuRef,
    agentColumnRef,
    handleAgentSelect,
    handleAgentRowClick,
    handleSubmenuToggle,
    handleEffortSelect,
    handleServiceTierSelect,
    handleModeSelect,
    handleLongContextToggle,
    handleAgentRestart,
    handleAgentLogin,
    restartingAgent,
    modelSectionExpanded,
    modeSectionExpanded,
    effortSectionExpanded,
    serviceTierSectionExpanded,
    setSubmenuAgent,
    setErrorAgent,
    setModelSectionExpanded,
    setModeSectionExpanded,
    setEffortSectionExpanded,
    setServiceTierSectionExpanded,
    setMenuHorizontalOffset,
    resetViewportMenuPosition,
    defaultExpandOptions,
    agent,
    model,
    allowDefaultModel,
    viewportMenu,
    menuPlacement,
    t,
  } = useAgentSelector(rest);

  return (
    <div ref={dropdownRef} style={{ position: "relative" }}>
      <AgentSelectorTrigger
        open={isOpen}
        agent={agent}
        compact={compact}
        showChevron={showChevron}
        warnUnavailable={rest.warnUnavailable}
        modelLabel={showModelLabel ? props.model : undefined}
        buttonTitle={buttonTitle}
        onClick={() => {
          resetViewportMenuPosition();
          setIsOpen((prev) => {
            const next = !prev;
            if (next) {
              setMenuHorizontalOffset(0);
              const selectedAgent = rest.agents.find((item) => item.name === agent);
              setSubmenuAgent(
                defaultExpandOptions && hasAgentOptions(selectedAgent)
                  ? agent
                  : null,
              );
              setErrorAgent(null);
              setModelSectionExpanded(!projectEffort);
              setModeSectionExpanded(false);
              setEffortSectionExpanded(false);
              setServiceTierSectionExpanded(false);
            } else {
              setMenuHorizontalOffset(0);
              setSubmenuAgent(null);
              setErrorAgent(null);
              setModelSectionExpanded(true);
              setModeSectionExpanded(false);
              setEffortSectionExpanded(false);
              setServiceTierSectionExpanded(false);
            }
            return next;
          });
        }}
      />

      {isOpen && (
        <AgentMenuPortal enabled={viewportMenu}>
          <div
            ref={menuRef}
            onMouseDown={(e) => e.preventDefault()}
            style={{
              ...projectAccentStyle(accent),
              position: viewportMenu ? "fixed" : "absolute",
              ...(viewportMenu
                ? {
                    top: viewportMenuPosition?.top ?? 0,
                    left: viewportMenuPosition?.left ?? 0,
                    visibility: viewportMenuPosition ? "visible" : "hidden",
                  }
                : menuPlacement === "bottom"
                  ? { top: "calc(100% + 8px)", right: 0 }
                  : { bottom: "calc(100% + 8px)", right: 0 }),
              background: "var(--menu-bg)",
              border: "1px solid var(--menu-border)",
              borderRadius: "12px",
              boxShadow: "0 8px 32px rgba(0,0,0,0.15)",
              zIndex: viewportMenu ? 10100 : 1000,
              width: "max-content",
              minWidth: "0",
              maxWidth: viewportMenuPosition && viewportMenu ? viewportMenuPosition.maxWidth : "calc(100vw - 16px)",
              boxSizing: "border-box",
              padding: "8px 0",
              display: "flex",
              alignItems: "stretch",
              maxHeight: viewportMenu && viewportMenuPosition ? Math.min(360, viewportMenuPosition.maxHeight) : "360px",
              transform:
                viewportMenu || menuHorizontalOffset === 0
                  ? undefined
                  : `translateX(${menuHorizontalOffset}px)`,
            }}
          >
            <AgentSelectorMenuHeader
              queuedSelection={queuedSelection}
              agents={rest.agents} agent={agent} lockModel={lockModel} agentColumnRef={agentColumnRef} submenuAgent={submenuAgentStatus?.name ?? null}
              submenuAgentStatus={submenuAgentStatus} errorAgent={errorAgentStatus?.name ?? null}
              errorAgentStatus={errorAgentStatus}
              handleSubmenuToggle={handleSubmenuToggle} handleAgentRowClick={handleAgentRowClick}
              setSubmenuAgent={setSubmenuAgent} setErrorAgent={setErrorAgent}
              setModelSectionExpanded={setModelSectionExpanded} setModeSectionExpanded={setModeSectionExpanded}
              setEffortSectionExpanded={setEffortSectionExpanded}
              setServiceTierSectionExpanded={setServiceTierSectionExpanded} t={t}
            />

            <div
              style={{
                width:
                  submenuAgentStatus || errorAgentStatus ? "fit-content" : "0",
                minWidth: submenuAgentStatus || errorAgentStatus ? "0" : "0",
                maxWidth:
                  submenuAgentStatus || errorAgentStatus
                    ? "min(40vw, 180px)"
                    : "0",
                borderLeft:
                  submenuAgentStatus || errorAgentStatus
                    ? "1px solid var(--menu-divider)"
                    : "none",
                height: "auto",
                maxHeight: `${AGENT_MENU_MAX_BODY_HEIGHT}px`,
                overflowY: "auto",
                overflowX: "hidden",
                transition: "width 0.16s ease, border-left-color 0.16s ease",
                boxSizing: "border-box",
              }}
            >
              {errorAgentStatus &&
              parseAgentErrorMessage(errorAgentStatus.error) ? (
                <AgentSelectorErrorBanner
                  errorAgentStatus={errorAgentStatus} handleAgentRestart={handleAgentRestart}
                  onAgentRestart={rest.onAgentRestart} onAgentLogin={handleAgentLogin}
                  restartingAgent={restartingAgent} t={t}
                />
              ) : submenuAgentStatus ? (
                <>
                  <SectionHeader
                    title={t("agent.model")}
                    expanded={modelSectionExpanded}
                    onToggle={() => {
                      if (projectEffort) {
                        setEffortSectionExpanded(false);
                        setServiceTierSectionExpanded(false);
                      }
                      setModelSectionExpanded((prev) => !prev);
                    }}
                    value={
                      allowDefaultModel && submenuAgentStatus.name === agent && !model
                        ? t("agent.defaultModel")
                        : submenuSelectedModel?.id || undefined
                    }
                  />
                  {modelSectionExpanded ? (
                    <fieldset disabled={lockModel} style={{ border: 0, margin: 0, padding: 0, minWidth: 0, opacity: lockModel ? 0.55 : 1 }}>
                      {allowDefaultModel && submenuModels.length > 0 ? (
                        <button
                          type="button"
                          onClick={() => handleAgentSelect(submenuAgentStatus.name, "", true)}
                          style={sectionItemStyle(
                            submenuAgentStatus.name === agent && !model,
                            false,
                          )}
                        >
                          <span style={{ fontSize: "13px", fontWeight: 500 }}>
                            {t("agent.defaultModel")}
                          </span>
                          <span style={{ fontSize: "11px", color: "var(--text-secondary)" }}>
                            {t("agent.defaultModelDescription")}
                          </span>
                        </button>
                      ) : null}
                      {submenuModels.map((item, index) => (
                        <ModelMenuItem
                          key={item.id}
                          item={item}
                          selected={
                            submenuAgentStatus.name === agent &&
                            !!model &&
                            item.id === (submenuSelectedModel?.id || "")
                          }
                          topBorder={
                            (allowDefaultModel && submenuModels.length > 0) ||
                            index > 0
                          }
                          onSelect={(agentName, modelId) => handleAgentSelect(agentName, modelId, true)}
                          agentName={submenuAgentStatus.name}
                        />
                      ))}
                    </fieldset>
                  ) : null}
                  {submenuModes.length > 0 ? (
                    <>
                      <SectionHeader
                        title={t("agent.mode")}
                        expanded={modeSectionExpanded}
                        onToggle={() => setModeSectionExpanded((prev) => !prev)}
                        topBorder={
                          modelSectionExpanded ||
                          submenuModels.length > 0 ||
                          !!submenuSelectedModel?.id
                        }
                        value={displayedMode || undefined}
                      />
                      {modeSectionExpanded ? (
                        <>
                          {submenuModes.map((item, index) => (
                            <button
                              key={item.id}
                              type="button"
                              onClick={() => handleModeSelect(item.id)}
                              style={sectionItemStyle(
                                item.id === displayedMode,
                                index > 0,
                              )}
                              title={item.description || item.id}
                            >
                              <span style={{ fontSize: "13px", fontWeight: 500 }}>
                                {item.name || item.id}
                              </span>
                              {item.description ? (
                                <span
                                  style={{
                                    fontSize: "11px",
                                    color: "var(--text-secondary)",
                                    whiteSpace: "normal",
                                    overflowWrap: "anywhere",
                                    wordBreak: "break-word",
                                  }}
                                >
                                  {item.description}
                                </span>
                              ) : null}
                            </button>
                          ))}
                        </>
                      ) : null}
                    </>
                  ) : null}
                  {submenuSupportsEffort && (!projectEffort || submenuAgentStatus.name === agent) ? (
                    <>
                      <SectionHeader
                        title={t("agent.effort")}
                        expanded={effortSectionExpanded}
                        onToggle={() => {
                          if (projectEffort) {
                            setModelSectionExpanded(false);
                            setServiceTierSectionExpanded(false);
                          }
                          setEffortSectionExpanded((prev) => !prev);
                        }}
                        topBorder={
                          modelSectionExpanded ||
                          submenuModels.length > 0 ||
                          !!submenuSelectedModel?.id ||
                          submenuModes.length > 0
                        }
                        value={displayedEffort}
                      />
                      {effortSectionExpanded ? (
                        <>
                          {projectEffort && (
                            <button type="button" onClick={() => handleEffortSelect("")}
                              style={sectionItemStyle(false, false)}>
                              {t("agent.defaultEffort")}
                            </button>
                          )}
                          {submenuEfforts.map((item, index) => (
                            <button
                              key={item}
                              type="button"
                              onClick={() => handleEffortSelect(item)}
                              style={sectionItemStyle(
                                item === displayedEffort.toLowerCase(),
                                index > 0,
                              )}
                            >
                              <span
                                style={{
                                  fontSize: "13px",
                                  fontWeight: 500,
                                  textTransform: "capitalize",
                                }}
                              >
                                {item}
                              </span>
                            </button>
                          ))}
                        </>
                      ) : null}
                    </>
                  ) : null}
                  {submenuSupportsLongContext && rest.onLongContextChange ? (
                    <button
                      type="button"
                      onClick={(e) => {
                        e.preventDefault();
                        e.stopPropagation();
                        handleLongContextToggle();
                      }}
                      style={{
                        display: "flex",
                        alignItems: "center",
                        justifyContent: "space-between",
                        gap: "12px",
                        width: "100%",
                        padding: "10px 12px",
                        border: "none",
                        borderTop:
                          modelSectionExpanded ||
                          submenuModels.length > 0 ||
                          !!submenuSelectedModel?.id ||
                          submenuModes.length > 0 ||
                          submenuSupportsEffort
                            ? "1px solid var(--menu-divider)"
                            : "none",
                        background: "transparent",
                        cursor: "pointer",
                        textAlign: "left",
                      }}
                    >
                      <span style={{ fontSize: "11px", fontWeight: 700, letterSpacing: "0.08em", textTransform: "uppercase", color: "var(--text-secondary)" }}>
                        {t("agent.longContext")}
                      </span>
                      <span
                        aria-hidden="true"
                        style={{
                          flex: "0 0 auto",
                          width: "36px",
                          height: "20px",
                          borderRadius: "999px",
                          padding: "2px",
                          boxSizing: "border-box",
                          background: longContextEnabled ? "var(--accent-color)" : "rgba(0,0,0,0.18)",
                          display: "inline-flex",
                          alignItems: "center",
                          justifyContent: longContextEnabled ? "flex-end" : "flex-start",
                          transition: "background 0.18s ease",
                        }}
                      >
                        <span
                          style={{
                            width: "16px",
                            height: "16px",
                            borderRadius: "50%",
                            background: "#fff",
                            boxShadow: "0 1px 3px rgba(0,0,0,0.2)",
                            transition: "transform 0.18s ease",
                          }}
                        />
                      </span>
                    </button>
                  ) : null}
                  {submenuSupportsServiceTier && (!projectEffort || submenuAgentStatus.name === agent) ? (
                    <>
                      <SectionHeader
                        title={t("agent.fastMode")}
                        expanded={serviceTierSectionExpanded}
                        onToggle={() => {
                          if (projectEffort) {
                            setModelSectionExpanded(false);
                            setEffortSectionExpanded(false);
                          }
                          setServiceTierSectionExpanded((prev) => !prev);
                        }}
                        topBorder={
                          modelSectionExpanded ||
                          submenuModels.length > 0 ||
                          !!submenuSelectedModel?.id ||
                          submenuModes.length > 0 ||
                          submenuSupportsEffort
                        }
                        value={fastModeEnabled ? t("agent.enabled") : t("agent.disabled")}
                      />
                      {serviceTierSectionExpanded ? (
                        <>
                          {(["off", "on"] as const).map((item, index) => (
                            <button
                              key={item}
                              type="button"
                              onClick={() => handleServiceTierSelect(item)}
                              style={sectionItemStyle(
                                (item === "on") === fastModeEnabled,
                                index > 0,
                              )}
                            >
                              <span
                                style={{
                                  fontSize: "13px",
                                  fontWeight: 500,
                                }}
                              >
                                {item === "on" ? t("agent.enabled") : t("agent.disabled")}
                              </span>
                            </button>
                          ))}
                        </>
                      ) : null}
                    </>
                  ) : null}
                </>
              ) : null}
            </div>
          </div>
        </AgentMenuPortal>
      )}
    </div>
  );
}
