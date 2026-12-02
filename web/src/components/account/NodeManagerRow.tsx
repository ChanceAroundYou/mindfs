import React from "react";
import { useI18n } from "../../i18n/index";
import { PALETTE } from "../../shared/nodePalette";
import type { NormalizedNodeRole } from "../../shared/nodeRole";
import { isSelfNodeLocal } from "../../shared/selfNodeStore";
import { PencilIcon } from "../action/composerIcons";
import { Button, IconButton } from "../common/Button";
import { RefreshIcon, TrashIcon } from "../file/icons";
import { CheckIconSmall } from "../task/taskIcons";
import { CloseIcon } from "../task/WorkflowNodeIcons";
import { Select } from "../common/Select";
import type { NodeConnection } from "../../shared/nodeTypes";
import { INPUT_STYLE, META_STYLE, MoveIcon, NODE_NAME_STYLE, NODE_ROW_STYLE, PromoteIcon } from "./nodeManagerUi";

export type NodeManagerRowProps = {
  node: NodeConnection;
  index: number;
  count: number;
  isSelf: boolean;
  status: { text: string; color: string };
  role: { text: string; color: string } | null;
  editing: boolean;
  nodeRole: (node: NodeConnection) => NormalizedNodeRole;
  editBusy: boolean;
  draftName: string;
  setDraftName: (value: string) => void;
  draftUrl: string;
  setDraftUrl: (value: string) => void;
  draftRelayName: string;
  setDraftRelayName: (value: string) => void;
  draftColor: string;
  setDraftColor: (value: string) => void;
  startEdit: (node: NodeConnection) => void;
  commitEdit: (node: NodeConnection) => void | Promise<void>;
  handleMove: (node: NodeConnection, direction: "up" | "down") => void;
  handleDelete: (node: NodeConnection) => Promise<void>;
  relayParts: (node: NodeConnection) => { base: string; name: string };
  roleSwitch: { nodeId: string; busy: boolean; message: string; error: string } | null;
  switchRole: (node: NodeConnection, target: "worker" | "edge") => Promise<void>;
  promote: { id: string; state: string; nodeId: string } | null;
  promoteBusy: boolean;
  canTakeOver: (node: NodeConnection) => boolean;
  takeoverReason: (node: NodeConnection) => string;
  startPromote: (node: NodeConnection) => Promise<void>;
  setEditingId: (value: string | null) => void;
};

export function NodeManagerRow(props: NodeManagerRowProps): React.ReactElement {
  const { t } = useI18n();
  const {
    node,
    index,
    count,
    isSelf,
    status,
    role,
    editing,
    nodeRole,
    editBusy,
    draftName,
    setDraftName,
    draftUrl,
    setDraftUrl,
    draftRelayName,
    setDraftRelayName,
    draftColor,
    setDraftColor,
    startEdit,
    commitEdit,
    handleMove,
    handleDelete,
    relayParts,
    roleSwitch,
    switchRole,
    promote,
    promoteBusy,
    canTakeOver,
    takeoverReason,
    startPromote,
    setEditingId,
  } = props;
  const canMoveUp = index > 1;
  const canMoveDown = index > 0 && index < count - 1;
  const statusText = role && status.text === role.text ? t("nodeManager.online") : status.text;
  const roleValue = nodeRole(node) as "worker" | "edge" | "controller";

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
                {isSelfNodeLocal() ? t("nodeManager.thisDevice") : t("nodeManager.currentNode")}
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
                gap: 6,
                marginLeft: "auto",
              }}
            >
              {!isSelf && (nodeRole(node) === "worker" || nodeRole(node) === "edge") ? (
                <div style={{ display: "flex", alignItems: "center", justifyContent: "flex-end", gap: 6, flexWrap: "nowrap" }}>
                  {String(node.instanceId || "").trim() ? (
                    // 远程切身份：worker / edge 走控制通道指令，controller 走接管流程。
                    // 「接管」按钮保留给主控交接；这里只做运行身份互换与入口。
                    <Select
                      ariaLabel={t("nodeManager.roleSwitchLabel")}
                      value={roleValue}
                      size="chip"
                      maxWidth={88}
                      disabled={
                        promoteBusy ||
                        !!promote ||
                        (roleSwitch?.nodeId === node.id && roleSwitch.busy)
                      }
                      options={[
                        { value: "worker", label: t("nodeManager.workerNode") },
                        { value: "edge", label: t("nodeManager.roleEdge") },
                        { value: "controller", label: t("nodeManager.roleController") },
                      ]}
                      onChange={(target) => {
                        if (target === roleValue) return;
                        if (target === "controller") void startPromote(node);
                        else void switchRole(node, target);
                      }}
                    />
                  ) : null}
                  <Button
                    variant="secondary"
                    icon={<PromoteIcon />}
                    disabled={promoteBusy || !!promote || !canTakeOver(node)}
                    title={takeoverReason(node) || undefined}
                    onClick={() => void startPromote(node)}
                  >
                    {t("nodeManager.promote")}
                  </Button>
                </div>
              ) : null}
              <div style={{ display: "flex", alignItems: "center", justifyContent: "flex-end", gap: 2, flexWrap: "nowrap" }}>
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
                {count > 1 ? (
                  // 上下移必须成组，窄屏下才不会被换行拆到两行。
                  <span style={{ display: "inline-flex", alignItems: "center", gap: 2, marginLeft: 2 }}>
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
                  </span>
                ) : null}
              </div>
              {!isSelf &&
              !String(node.instanceId || "").trim() &&
              (nodeRole(node) === "worker" || nodeRole(node) === "edge") ? (
                <div
                  title={takeoverReason(node) || undefined}
                  style={{
                    fontSize: 10,
                    lineHeight: "14px",
                    color: "var(--text-secondary)",
                    textAlign: "right",
                    maxWidth: 280,
                  }}
                >
                  {t("nodeManager.relayIdentityMissing")}
                </div>
              ) : null}
              {roleSwitch?.nodeId === node.id && (roleSwitch.busy || roleSwitch.message || roleSwitch.error) ? (
                <div
                  style={{
                    fontSize: 10,
                    lineHeight: "14px",
                    color: roleSwitch.error ? "#dc2626" : "var(--text-secondary)",
                    textAlign: "right",
                    maxWidth: 280,
                  }}
                >
                  {roleSwitch.busy
                    ? t("nodeManager.roleSwitchBusy")
                    : roleSwitch.error || roleSwitch.message}
                </div>
              ) : null}
            </div>
          )}
        </div>
      );
}
