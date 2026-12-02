import React from "react";
import { useI18n } from "../../i18n/index";
import { PALETTE } from "../../shared/nodePalette";
import { isSelfNodeConnection } from "../../shared/selfNodeStore";
import { PencilIcon, PlusIcon } from "../action/composerIcons";
import { Button, IconButton } from "../common/Button";
import { ChevronIcon } from "../common/ChevronIcon";
import { RefreshIcon, TrashIcon } from "../file/icons";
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

const PANEL_STYLE: React.CSSProperties = {
  position: "absolute",
  top: "calc(100% + 6px)",
  left: "8px",
  right: "8px",
  zIndex: 35,
  padding: "12px",
  borderRadius: 12,
  border: "1px solid var(--border-color)",
  background: "var(--menu-bg)",
  boxShadow: "0 12px 30px rgba(15,23,42,0.14)",
  display: "flex",
  flexDirection: "column",
  gap: 10,
  maxHeight: 440,
  overflow: "auto",
};

const EMBEDDED_PANEL_STYLE: React.CSSProperties = {
  position: "relative",
  padding: "12px",
  borderRadius: 12,
  border: "1px solid var(--border-color)",
  background: "var(--menu-bg)",
  display: "flex",
  flexDirection: "column",
  gap: 10,
  overflow: "visible",
};

const INPUT_STYLE: React.CSSProperties = {
  width: "100%",
  borderRadius: 8,
  border: "1px solid var(--border-color)",
  padding: "8px 10px",
  fontSize: 12,
  boxSizing: "border-box",
};

const NODE_ROW_STYLE: React.CSSProperties = {
  display: "flex",
  flexDirection: "column",
  gap: 6,
  border: "1px solid var(--border-color)",
  borderRadius: 10,
  padding: "8px 10px",
};

const NODE_NAME_STYLE: React.CSSProperties = {
  minWidth: 0,
  fontSize: 12,
  fontWeight: 600,
  overflow: "hidden",
  textOverflow: "ellipsis",
  whiteSpace: "nowrap",
};

const META_STYLE: React.CSSProperties = {
  fontSize: 11,
  color: "var(--text-secondary)",
  overflowWrap: "anywhere",
};

function MoveIcon({ direction }: { direction: "up" | "down" }): React.ReactElement {
  return (
    <span
      style={{
        display: "inline-flex",
        transform: direction === "up" ? "rotate(-90deg)" : "rotate(90deg)",
      }}
    >
      <ChevronIcon open={false} size={12} />
    </span>
  );
}

function PromoteIcon(): React.ReactElement {
  return (
    <svg
      width="13"
      height="13"
      viewBox="0 0 16 16"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.6"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      <path d="M8 14V3" />
      <path d="M3.5 7.5 8 3l4.5 4.5" />
      <path d="M3 14h10" />
    </svg>
  );
}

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

      {nodes.map((node, index) => {
        const isSelf = isSelfNodeConnection(node);
        // 首行固定：主控置顶由服务端保证，第一行与第二行的「上移」都不可用。
        const canMoveUp = index > 1;
        const canMoveDown = index > 0 && index < nodes.length - 1;
        const status = statusLabel(node);
        const role = roleLabel(node);
        const editing = editingId === node.id;
        // worker 的角色与在线状态曾经显示成同一个词，这里保留角色徽标，状态只报在线。
        const statusText = role && status.text === role.text ? t("nodeManager.online") : status.text;

        return (
          <div key={node.id} style={NODE_ROW_STYLE}>
            <div style={{ display: "flex", alignItems: "center", gap: 6, minWidth: 0 }}>
              <span
                style={{
                  width: 8,
                  height: 8,
                  borderRadius: "50%",
                  background: node.color,
                  display: "inline-block",
                  flex: "0 0 auto",
                }}
              />
              {editing ? (
                <input
                  value={draftName}
                  onChange={(e) => setDraftName(e.target.value)}
                  placeholder={t("login.nodeNamePlaceholder")}
                  autoFocus
                  style={{ ...INPUT_STYLE, flex: 1, minWidth: 0, padding: "4px 8px" }}
                />
              ) : (
                <span style={NODE_NAME_STYLE}>{node.name}</span>
              )}
              {!editing && role ? (
                <span
                  title={role.text}
                  style={{
                    flex: "0 0 auto",
                    fontSize: 10,
                    lineHeight: "16px",
                    padding: "0 6px",
                    borderRadius: 999,
                    border: `1px solid ${role.color}`,
                    color: role.color,
                    background: `${role.color}14`,
                    whiteSpace: "nowrap",
                  }}
                >
                  {role.text}
                </span>
              ) : null}
              {!editing && isSelf ? (
                <span
                  title={t("nodeManager.thisNodeHint")}
                  style={{
                    flex: "0 0 auto",
                    fontSize: 10,
                    lineHeight: "16px",
                    padding: "0 5px",
                    borderRadius: 4,
                    color: "var(--text-secondary)",
                    background: "var(--bg-hover, rgba(127,127,127,0.12))",
                    whiteSpace: "nowrap",
                  }}
                >
                  {t("nodeManager.thisDevice")}
                </span>
              ) : null}
              {!editing ? (
                <span
                  style={{
                    marginLeft: "auto",
                    display: "inline-flex",
                    alignItems: "center",
                    gap: 4,
                    flex: "0 0 auto",
                    fontSize: 11,
                    color: status.color,
                    whiteSpace: "nowrap",
                  }}
                >
                  <span style={{ width: 6, height: 6, borderRadius: "50%", background: status.color }} />
                  {statusText}
                </span>
              ) : null}
            </div>

            {editing ? (
              <>
                <input
                  value={draftUrl}
                  onChange={(e) => setDraftUrl(e.target.value)}
                  placeholder={
                    isSelf
                      ? t("nodeManager.thisDevice")
                      : node.relayUrl
                        ? t("nodeManager.directPlaceholder")
                        : t("login.nodeUrlPlaceholder")
                  }
                  disabled={isSelf}
                  style={{
                    ...INPUT_STYLE,
                    fontSize: 11,
                    padding: "4px 8px",
                    opacity: isSelf ? 0.6 : 1,
                    cursor: isSelf ? "not-allowed" : "text",
                  }}
                />
                {/* relay 名字由主控的 edges 表决定路由，删改都走控制面接口，
                    所以这里只开放尾名：前缀是部署入口，改了整条兜底地址就断了。 */}
                {!isSelf ? (
                  relayParts(node).base ? (
                    <div style={{ display: "flex", alignItems: "center", gap: 6 }}>
                      <span style={{ fontSize: 11, color: "var(--text-secondary)", flex: "0 0 auto" }}>
                        {t("nodeManager.relayLabel")}
                      </span>
                      <span
                        title={relayParts(node).base}
                        style={{
                          ...META_STYLE,
                          flex: "1 1 auto",
                          minWidth: 0,
                          overflow: "hidden",
                          textOverflow: "ellipsis",
                          whiteSpace: "nowrap",
                        }}
                      >
                        {relayParts(node).base}
                      </span>
                      <input
                        value={draftRelayName}
                        onChange={(e) => setDraftRelayName(e.target.value)}
                        placeholder={t("nodeManager.relayTailPlaceholder")}
                        style={{ ...INPUT_STYLE, fontSize: 11, padding: "4px 8px", width: 110, flex: "0 0 auto" }}
                      />
                    </div>
                  ) : (
                    <div style={{ ...META_STYLE, fontSize: 10 }}>{t("nodeManager.relayNotRegistered")}</div>
                  )
                ) : null}
              </>
            ) : (
              <div style={META_STYLE}>
                {/* 直连是可选项、relay 是兜底：有直连就显示直连，同时标出兜底通道，
                    否则用户看不出这台机器还有第二条路可走；只有 relay 时直接显示兜底地址。 */}
                {node.url
                  ? node.url
                  : node.relayUrl
                    ? t("nodeManager.viaRelay", { url: node.relayUrl })
                    : t("nodeManager.thisDevice")}
                {node.url && node.relayUrl && (
                  <div style={{ marginTop: 2, opacity: 0.8 }}>
                    {t("nodeManager.viaRelay", { url: node.relayUrl })}
                  </div>
                )}
              </div>
            )}

            {editing ? (
              <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
                <div style={{ display: "flex", alignItems: "center", gap: 6 }}>
                  <span style={{ fontSize: 11, color: "var(--text-secondary)" }}>{t("nodeManager.color")}</span>
                  {PALETTE.map((color) => (
                    <button
                      key={color}
                      type="button"
                      aria-label={color}
                      onClick={() => setDraftColor(color)}
                      style={{
                        width: 18,
                        height: 18,
                        borderRadius: "50%",
                        background: color,
                        border: draftColor === color ? "2px solid var(--text-color)" : "2px solid transparent",
                        cursor: "pointer",
                        padding: 0,
                      }}
                    />
                  ))}
                </div>
                <div style={{ display: "flex", gap: 8 }}>
                  <Button
                    variant="secondary"
                    icon={<CloseIcon size={12} />}
                    onClick={() => {
                      setEditingId(null);
                      setDraftName("");
                      setDraftUrl("");
                    }}
                  >
                    {t("common.cancel")}
                  </Button>
                  <Button
                    variant="primary"
                    disabled={editBusy}
                    icon={<CheckIconSmall />}
                    onClick={() => void commitEdit(node)}
                  >
                    {editBusy ? t("nodeManager.checking") : t("common.save")}
                  </Button>
                </div>
              </div>
            ) : (
              <div
                style={{
                  display: "flex",
                  flexDirection: "column",
                  alignItems: "flex-end",
                  gap: 4,
                  marginLeft: "auto",
                }}
              >
                <div style={{ display: "flex", alignItems: "center", justifyContent: "flex-end", gap: 6, flexWrap: "wrap" }}>
                  {!isSelf && (nodeRole(node) === "worker" || nodeRole(node) === "edge") ? (
                    <Button
                      variant="secondary"
                      icon={<PromoteIcon />}
                      disabled={promoteBusy || !!promote || !canTakeOver(node)}
                      title={takeoverReason(node) || undefined}
                      onClick={() => void startPromote(node)}
                    >
                      {t("nodeManager.promote")}
                    </Button>
                  ) : null}
                  <IconButton
                    label={t("common.edit")}
                    onClick={() => startEdit(node)}
                    icon={<PencilIcon size={13} />}
                  />
                  {!isSelf ? (
                    <IconButton
                      label={t("common.delete")}
                      onClick={() => void handleDelete(node)}
                      icon={<TrashIcon size={13} />}
                      style={{ color: "#dc2626" }}
                    />
                  ) : null}
                  {nodes.length > 1 ? (
                    <>
                      <IconButton
                        label={t("nodeManager.moveUp")}
                        disabled={!canMoveUp}
                        onClick={() => void handleMove(node, "up")}
                        icon={<MoveIcon direction="up" />}
                      />
                      <IconButton
                        label={t("nodeManager.moveDown")}
                        disabled={!canMoveDown}
                        onClick={() => void handleMove(node, "down")}
                        icon={<MoveIcon direction="down" />}
                      />
                    </>
                  ) : null}
                </div>
                {!isSelf && takeoverReason(node) ? (
                  <div
                    style={{
                      fontSize: 10,
                      lineHeight: "14px",
                      color: "var(--text-secondary)",
                      textAlign: "right",
                      maxWidth: 280,
                    }}
                  >
                    {t("nodeManager.takeoverUnavailable", { reason: takeoverReason(node) })}
                  </div>
                ) : null}
              </div>
            )}
          </div>
        );
      })}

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