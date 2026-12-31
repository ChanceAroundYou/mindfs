import React from "react";
import { useI18n } from "../../i18n/index";
import type { AgentConfigSyncResult, ManagedAgentFiles, ManagedAgentReceipt } from "../../shared/agentTypes";
import { agentConfigActionRowStyle, agentConfigHintStyle, agentConfigSecondaryButtonStyle } from "./agentConfigStyles";
import { useManagedAgentFiles } from "./useManagedAgentFiles";

type AgentConfigSyncStatusProps = {
  status: AgentConfigSyncResult | null;
  busy: boolean;
  onRetry: () => void;
};

export function AgentConfigSyncStatus({ status, busy, onRetry }: AgentConfigSyncStatusProps) {
  const { t } = useI18n();
  const state = status?.state || "idle";
  const label = t(`agentConfig.syncState.${state}`);
  return (
    <div style={{ ...agentConfigHintStyle, border: "1px solid var(--border-color)", borderRadius: "8px", padding: "8px" }}>
      <div style={agentConfigActionRowStyle}>
        <div style={{ flex: 1, minWidth: 0 }}>
          <div style={{ fontWeight: 700, color: state === "conflict" || state === "invalid" ? "#dc2626" : "var(--text-primary)" }}>
            {t("agentConfig.syncStatus", { state: label })}
          </div>
          {status?.message ? <div style={{ marginTop: "3px", overflowWrap: "anywhere" }}>{status.message}</div> : null}
        </div>
        <button
          type="button"
          disabled={busy || state === "syncing"}
          onClick={onRetry}
          style={agentConfigSecondaryButtonStyle(busy || state === "syncing")}
        >
          {busy || state === "syncing" ? t("agentConfig.syncing") : t("agentConfig.retrySync")}
        </button>
      </div>
      {status?.last_success_at ? (
        <div style={{ marginTop: "4px" }}>{t("agentConfig.lastSync", { time: status.last_success_at })}</div>
      ) : null}
      <ManagedAgentFilesEditor />
    </div>
  );
}

function ManagedAgentFilesEditor() {
  const { t } = useI18n();
  const managedFiles = useManagedAgentFiles();
  const [listing, setListing] = React.useState<ManagedAgentFiles | null>(null);
  const [loading, setLoading] = React.useState(true);
  const [error, setError] = React.useState("");
  const [search, setSearch] = React.useState("");
  const [selected, setSelected] = React.useState("");
  const [baseSHA, setBaseSHA] = React.useState("");
  const [content, setContent] = React.useState("");
  const [saving, setSaving] = React.useState(false);
  const [loadingFile, setLoadingFile] = React.useState(false);
  const [newSkillID, setNewSkillID] = React.useState("");
  const [newSkillOpen, setNewSkillOpen] = React.useState(false);
  const sequence = React.useRef(0);
  // Keep the loaded version separate from the textarea value so polling or refreshes
  // cannot replace an in-progress edit.
  const loadedContent = React.useRef("");
  const draftDirty = selected !== "" && baseSHA !== "" && content !== loadedContent.current;

  React.useEffect(() => {
    let live = true;
    setLoading(true);
    void managedFiles.list().then((result) => {
      if (!live) return;
      setListing(result);
      setError("");
    }).catch((reason) => {
      if (live) setError(String(reason?.message || reason));
    }).finally(() => {
      if (live) setLoading(false);
    });
    return () => { live = false; };
  }, [managedFiles]);

  const openFile = async (name: string) => {
    if (!listing?.can_edit || draftDirty || loadingFile || saving) return;
    const current = ++sequence.current;
    setError("");
    setLoadingFile(true);
    setSelected(name);
    try {
      const file = await managedFiles.read(name);
      if (current !== sequence.current) return;
      loadedContent.current = file.content;
      setContent(file.content);
      setBaseSHA(file.sha256);
    } catch (reason: any) {
      if (current === sequence.current) setError(String(reason?.message || reason));
    } finally {
      if (current === sequence.current) setLoadingFile(false);
    }
  };

  const startNewSkill = () => {
    const id = newSkillID.trim().toLowerCase();
    if (!/^[a-z0-9][a-z0-9._-]{0,95}$/.test(id)) {
      setError(t("agentConfig.managedSkillNameInvalid"));
      return;
    }
    if (draftDirty || loadingFile || saving || !listing?.can_edit) return;
    const name = `skills/${id}/SKILL.md`;
    sequence.current++;
    loadedContent.current = "";
    setSelected(name);
    setBaseSHA("new:");
    setContent(`---\nname: ${id}\ndescription: ${t("agentConfig.managedSkillDescriptionPlaceholder")}\n---\n\n`);
    setNewSkillOpen(false);
    setNewSkillID("");
    setError("");
  };

  const save = async () => {
    if (!selected || !listing?.can_edit || !listing.ready || saving) return;
    setSaving(true);
    setError("");
    try {
      const saved = await managedFiles.save({ name: selected, content, baseSHA256: baseSHA === "new:" ? "" : baseSHA });
      loadedContent.current = content;
      setBaseSHA(saved.sha256);
      setListing((previous) => previous ? { ...previous, files: previous.files.includes(selected) ? previous.files : [...previous.files, selected].sort() } : previous);
    } catch (reason: any) {
      setError(String(reason?.message || reason));
    } finally {
      setSaving(false);
    }
  };

  const discard = () => {
    sequence.current++;
    setSelected("");
    setContent("");
    setBaseSHA("");
    loadedContent.current = "";
    setError("");
  };

  const filteredFiles = (listing?.files || []).filter((name) => name.toLowerCase().includes(search.toLowerCase()));
  return (
    <section style={{ marginTop: "10px", borderTop: "1px solid var(--border-color)", paddingTop: "9px" }}>
      <div style={{ fontWeight: 700, marginBottom: "6px" }}>{t("agentConfig.managedFilesTitle")}</div>
      <div style={{ ...agentConfigHintStyle, marginBottom: "7px" }}>{t("agentConfig.managedFilesHint")}</div>
      {loading ? <div>{t("agentConfig.managedFilesLoading")}</div> : null}
      {error ? <div role="alert" style={{ color: "#dc2626", overflowWrap: "anywhere", margin: "4px 0" }}>{error}</div> : null}
      {listing ? <>
        {!listing.ready ? <div style={{ color: "#b45309", marginBottom: "6px" }}>{t("agentConfig.managedFilesNotReady")}</div> : null}
        <div style={{ ...agentConfigActionRowStyle, flexWrap: "wrap", marginBottom: "7px" }}>
          <input aria-label={t("agentConfig.managedFilesSearch")} placeholder={t("agentConfig.managedFilesSearch")} value={search} onChange={(event) => setSearch(event.target.value)} style={{ flex: "1 1 180px", minWidth: 0 }} />
          {listing.can_edit ? <button type="button" style={agentConfigSecondaryButtonStyle(false)} onClick={() => setNewSkillOpen((open) => !open)}>{t("agentConfig.managedNewSkill")}</button> : <span>{t("agentConfig.managedReadOnly")}</span>}
        </div>
        {newSkillOpen ? <div style={{ ...agentConfigActionRowStyle, flexWrap: "wrap", marginBottom: "7px" }}>
          <input aria-label={t("agentConfig.managedSkillName")} placeholder={t("agentConfig.managedSkillName")} value={newSkillID} onChange={(event) => setNewSkillID(event.target.value)} />
          <button type="button" style={agentConfigSecondaryButtonStyle(false)} onClick={startNewSkill}>{t("agentConfig.managedCreateSkill")}</button>
        </div> : null}
        {listing.receipts.length ? <div style={{ marginBottom: "7px" }}>
          <div style={{ fontWeight: 600 }}>{t("agentConfig.managedDevices")}</div>
          {listing.receipts.map((receipt: ManagedAgentReceipt) => <div key={receipt.instance_id} style={{ overflowWrap: "anywhere" }}>{receipt.instance_id}: {receipt.state}{receipt.at ? ` · ${receipt.at}` : ""}</div>)}
        </div> : null}
        <div style={{ display: "grid", gridTemplateColumns: "minmax(120px, 0.8fr) minmax(0, 1.6fr)", gap: "8px" }}>
          <div style={{ maxHeight: "220px", overflowY: "auto", minWidth: 0 }}>
            {filteredFiles.map((name) => <button key={name} type="button" onClick={() => void openFile(name)} disabled={!listing.can_edit || draftDirty || saving || loadingFile} aria-current={selected === name ? "true" : undefined} style={{ display: "block", textAlign: "left", width: "100%", overflowWrap: "anywhere", opacity: selected === name ? 1 : 0.8 }}>{name}</button>)}
            {filteredFiles.length === 0 ? <div>{t("agentConfig.managedFilesEmpty")}</div> : null}
          </div>
          {selected ? <div style={{ minWidth: 0 }}>
            <div style={{ ...agentConfigActionRowStyle, flexWrap: "wrap", marginBottom: "5px" }}>
              <strong style={{ flex: 1, overflowWrap: "anywhere" }}>{selected}</strong>
              {listing.can_edit ? <button type="button" disabled={!draftDirty || saving || loadingFile || !listing.ready} style={agentConfigSecondaryButtonStyle(!draftDirty || saving || loadingFile || !listing.ready)} onClick={() => void save()}>{saving ? t("agentConfig.managedSaving") : loadingFile ? t("agentConfig.managedFilesLoading") : t("agentConfig.managedSave")}</button> : null}
              {draftDirty ? <button type="button" disabled={saving || loadingFile} style={agentConfigSecondaryButtonStyle(saving || loadingFile)} onClick={discard}>{t("agentConfig.managedDiscard")}</button> : null}
            </div>
            <textarea aria-label={selected} value={content} readOnly={!listing.can_edit || !listing.ready || loadingFile || saving} onChange={(event) => setContent(event.target.value)} spellCheck={false} style={{ width: "100%", minHeight: "220px", resize: "vertical", boxSizing: "border-box", fontFamily: "monospace", fontSize: "12px" }} />
          </div> : <div style={agentConfigHintStyle}>{t("agentConfig.managedChooseFile")}</div>}
        </div>
      </> : null}
    </section>
  );
}
