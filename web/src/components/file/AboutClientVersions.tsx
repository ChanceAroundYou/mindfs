import React from "react";

import { useClientUpdates, type ClientVersionRow } from "../../hooks/useClientUpdates";
import { useI18n } from "../../i18n/index";

const roleLabelKey = {
  controller: "nodeManager.roleController",
  worker: "nodeManager.workerNode",
  edge: "nodeManager.roleEdge",
} as const;

const roleColor: Record<string, string> = {
  controller: "#2563eb",
  worker: "#16a34a",
  edge: "#7c3aed",
};

const primaryButtonStyle: React.CSSProperties = {
  border: "1px solid var(--border-color)",
  background: "var(--accent-color)",
  color: "#fff",
  borderRadius: "8px",
  padding: "4px 10px",
  cursor: "pointer",
  fontSize: "11px",
  whiteSpace: "nowrap",
};

type ClientRowProps = {
  row: ClientVersionRow;
  busy: boolean;
  onInstall: (row: ClientVersionRow) => void;
};

/** 单个节点的版本行：名称 + 角色胶囊 + 版本 + 更新状态/按钮。 */
function ClientRow({ row, busy, onInstall }: ClientRowProps) {
  const { t } = useI18n();
  const label = row.role ? t(roleLabelKey[row.role]) : "";
  let status = t("clientUpdate.unreachable");
  if (row.reachable) {
    if (row.hasUpdate) status = row.canInstall ? "" : t("clientUpdate.available", { version: row.latestVersion });
    else if (row.role === "worker") status = t("clientUpdate.workerManaged");
    else if (row.drift === "behind") status = t("clientUpdate.behind", { version: row.newestVersion });
    else if (row.drift === "diverged") status = t("clientUpdate.diverged");
    else if (row.checked && row.drift === "current") status = t("clientUpdate.upToDate");
    else status = "";
  }
  const showInstall = row.hasUpdate && row.canInstall;
  return (
    <div style={{ display: "flex", alignItems: "center", gap: 8, minWidth: 0 }}>
      <div style={{ display: "flex", alignItems: "center", gap: 6, flex: 1, minWidth: 0 }}>
        <span style={{ fontSize: "12px", overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>
          {row.name}
        </span>
        {label ? (
          <span style={{ fontSize: "10px", color: roleColor[row.role] || "var(--text-secondary)", border: `1px solid ${roleColor[row.role] || "var(--border-color)"}`, borderRadius: "999px", padding: "0 6px", lineHeight: "16px", whiteSpace: "nowrap" }}>
            {label}
          </span>
        ) : null}
        {row.self ? (
          <span style={{ fontSize: "10px", color: "var(--text-secondary)", whiteSpace: "nowrap" }}>
            {t("clientUpdate.self")}
          </span>
        ) : null}
        <span style={{ fontSize: "11px", color: "var(--text-secondary)", overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>
          {row.version || t("clientUpdate.unknownVersion")}
        </span>
      </div>
      {showInstall ? (
        <button type="button" disabled={busy} onClick={() => onInstall(row)} style={{ ...primaryButtonStyle, opacity: busy ? 0.7 : 1, cursor: busy ? "default" : "pointer" }}>
          {busy ? t("clientUpdate.installing") : t("clientUpdate.install", { version: row.latestVersion })}
        </button>
      ) : (
        <span style={{ fontSize: "11px", color: "var(--text-secondary)", whiteSpace: "nowrap" }}>{status}</span>
      )}
    </div>
  );
}

/** 关于页的「各客户端版本」区块：服务端各节点 + 安卓应用。 */
export function AboutClientVersions({ android }: { android: React.ReactNode }) {
  const { t } = useI18n();
  const { rows, loading, error, busyNodeId, refresh, install } = useClientUpdates();
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
      <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between" }}>
        <span style={{ fontSize: "11px", fontWeight: 600 }}>{t("clientUpdate.title")}</span>
        <button type="button" disabled={loading} onClick={() => { void refresh(); }} style={{ border: "none", background: "transparent", color: "var(--accent-color)", cursor: loading ? "default" : "pointer", fontSize: "11px", padding: 0 }}>
          {loading ? t("clientUpdate.loading") : t("clientUpdate.refresh")}
        </button>
      </div>
      {rows.map((row) => (
        <ClientRow key={row.nodeId} row={row} busy={busyNodeId === row.nodeId} onInstall={(r) => { void install(r); }} />
      ))}
      {android}
      {error ? (
        <p style={{ margin: 0, fontSize: "11px", color: "var(--text-secondary)", whiteSpace: "pre-wrap" }}>{error}</p>
      ) : null}
    </div>
  );
}