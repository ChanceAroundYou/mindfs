import React from "react";
import { useI18n } from "../../i18n/index";
import { isSelfNodeConnection } from "../../shared/selfNodeStore";
import { NodeManagerRow } from "./NodeManagerRow";
import { EMBEDDED_PANEL_STYLE, INPUT_STYLE, PANEL_STYLE } from "./nodeManagerUi";
import { PlusIcon } from "../action/composerIcons";
import { Button, IconButton } from "../common/Button";
import { ChevronIcon } from "../common/ChevronIcon";
import { RefreshIcon } from "../file/icons";
import { CheckIconSmall } from "../task/taskIcons";
import { CloseIcon } from "../task/WorkflowNodeIcons";
import { LocalIdentitySection } from "./LocalIdentitySection";
import { useNodeManagerPanel } from "./useNodeManagerPanel";

// 挂载即"打开"（与它替换掉的 add/remove/edit 三个 popover 一致），外部点击由面板自己收。
type NodeManagerPanelProps = {
  onClose: () => void;
  onRefreshAll?: () => Promise<void>;
  embedded?: boolean;
};


export function NodeManagerPanel({ onClose, onRefreshAll, embedded = false }: NodeManagerPanelProps): React.ReactElement {
  const { t } = useI18n();
  const {
    rootRef,
    nodes,
    probeStatus,
    editingId,
    draftName,
    draftUrl,
    draftRelayName,
    draftColor,
    editBusy,
    addOpen,
    addName,
    addUrl,
    addBusy,
    addError,
    promote,
    promoteBusy,
    promoteError,
    promoteNotice,
    error,
    statusLabel,
    roleLabel,
    nodeRole,
    refreshSpin,
    setEditingId,
    setDraftName,
    setDraftUrl,
    setDraftRelayName,
    setDraftColor,
    setAddOpen,
    setAddName,
    setAddUrl,
    setAddError,
    startEdit,
    commitEdit,
    handleMove,
    handleDelete,
    handleAdd,
    canTakeOver,
    takeoverReason,
    relayParts,
    roleSwitch,
    switchRole,
    startPromote,
    commitPromote,
    cancelPromote,
  } = useNodeManagerPanel({ onClose, onRefreshAll, embedded });

  return (
    <div ref={rootRef} style={embedded ? EMBEDDED_PANEL_STYLE : PANEL_STYLE}>
      <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
        <div style={{ fontWeight: 700, fontSize: 12, flex: 1 }}>{t("nodeManager.title")}</div>
        <IconButton
          label={t("common.refresh")}
          disabled={refreshSpin.refreshing}
          onClick={() => void refreshSpin.handleClick()}
          onMouseDown={() => refreshSpin.setPressed(true)}
          onMouseUp={() => refreshSpin.setPressed(false)}
          onMouseLeave={() => refreshSpin.setPressed(false)}
          icon={<RefreshIcon size={14} spinning={refreshSpin.refreshing} />}
        />
      </div>

      <LocalIdentitySection />

      {nodes.map((node, index) => (
        <NodeManagerRow
          key={node.id}
          node={node}
          index={index}
          count={nodes.length}
          isSelf={isSelfNodeConnection(node)}
          status={statusLabel(node)}
          role={roleLabel(node)}
          editing={editingId === node.id}
          nodeRole={nodeRole}
          editBusy={editBusy}
          draftName={draftName}
          setDraftName={setDraftName}
          draftUrl={draftUrl}
          setDraftUrl={setDraftUrl}
          draftRelayName={draftRelayName}
          setDraftRelayName={setDraftRelayName}
          draftColor={draftColor}
          setDraftColor={setDraftColor}
          startEdit={startEdit}
          commitEdit={commitEdit}
          handleMove={handleMove}
          handleDelete={handleDelete}
          relayParts={relayParts}
          roleSwitch={roleSwitch}
          switchRole={switchRole}
          promote={promote}
          promoteBusy={promoteBusy}
          canTakeOver={canTakeOver}
          takeoverReason={takeoverReason}
          startPromote={startPromote}
          setEditingId={setEditingId}
        />
      ))}

      {promote ? (
        <div
          style={{
            display: "flex",
            flexDirection: "column",
            gap: 8,
            border: "1px solid var(--border-color)",
            borderRadius: 10,
            padding: "8px 10px",
          }}
        >
          <div style={{ fontSize: 11 }}>
            {promote.state === "standby"
              ? t("nodeManager.promoteReady", { name: nodes.find((n) => n.id === promote.nodeId)?.name || "" })
              : t("nodeManager.promotePending", { name: nodes.find((n) => n.id === promote.nodeId)?.name || "" })}
          </div>
          <div style={{ display: "grid", gridTemplateColumns: "1fr 1fr", gap: 8 }}>
            <Button
              variant="secondary"
              icon={<CloseIcon size={12} />}
              disabled={promoteBusy}
              onClick={() => void cancelPromote()}
            >
              {t("nodeManager.cancelPromote")}
            </Button>
            <Button
              variant="primary"
              icon={<CheckIconSmall />}
              disabled={promoteBusy || promote.state !== "standby"}
              onClick={() => void commitPromote()}
            >
              {t("nodeManager.commitPromote")}
            </Button>
          </div>
        </div>
      ) : null}
      {promoteError ? <div style={{ color: "#dc2626", fontSize: 12 }}>{promoteError}</div> : null}
      {promoteNotice ? <div style={{ color: "#16a34a", fontSize: 12 }}>{promoteNotice}</div> : null}

      {addOpen ? (
        <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
          <input
            value={addName}
            onChange={(e) => setAddName(e.target.value)}
            placeholder={t("login.nodeNamePlaceholder")}
            style={INPUT_STYLE}
          />
          <input
            value={addUrl}
            onChange={(e) => setAddUrl(e.target.value)}
            placeholder={t("login.nodeUrlPlaceholder")}
            style={INPUT_STYLE}
          />
          {addError ? <div style={{ color: "#dc2626", fontSize: 12 }}>{addError}</div> : null}
          <div style={{ display: "grid", gridTemplateColumns: "1fr 1fr", gap: 8 }}>
            <Button
              variant="secondary"
              icon={<CloseIcon size={12} />}
              onClick={() => {
                setAddOpen(false);
                setAddError("");
              }}
            >
              {t("common.cancel")}
            </Button>
            <Button
              variant="primary"
              disabled={addBusy || !addName.trim() || !addUrl.trim()}
              icon={<CheckIconSmall />}
              onClick={() => void handleAdd()}
            >
              {addBusy ? t("nodeManager.checking") : t("common.save")}
            </Button>
          </div>
        </div>
      ) : (
        <Button
          variant="secondary"
          icon={<PlusIcon size={14} />}
          onClick={() => {
            setAddOpen(true);
            setAddError("");
          }}
          style={{ width: "100%" }}
        >
          {t("nodeManager.addNode")}
        </Button>
      )}

      {error ? <div style={{ color: "#dc2626", fontSize: 12 }}>{error}</div> : null}
    </div>
  );
}