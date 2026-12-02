import React from "react";
import { useI18n } from "../../i18n/index";
import { protectedJSON } from "../../services/net/api";
import { controlPath } from "../../services/net/controlPlane";
import type { NormalizedNodeRole } from "../../shared/nodeRole";
import { confirmDialog } from "../../services/dialog";
import type { NodeConnection } from "../../services/net/nodeRegistry";

// 主控交接（接管）的状态机放在单独 hook 里：节点面板本身只负责渲染行。
// 切主控不走远程角色切换——交接有账户绑定、generation 与快照，必须走这里。
export function useNodePromote({
  onRefreshAll,
  roleOf,
  blockedReason,
}: {
  onRefreshAll?: () => Promise<unknown> | unknown;
  roleOf: (node: NodeConnection) => NormalizedNodeRole;
  /** 服务端资格不允许时返回可读原因；放行返回空串。 */
  blockedReason: (node: NodeConnection) => string;
}) {
  const { t } = useI18n();
  const [promote, setPromote] = React.useState<{ id: string; state: string; nodeId: string } | null>(null);
  const [promoteBusy, setPromoteBusy] = React.useState(false);
  const [promoteError, setPromoteError] = React.useState("");
  const [promoteNotice, setPromoteNotice] = React.useState("");

  React.useEffect(() => {
    const id = promote?.id;
    if (!id) return;
    let active = true;
    const poll = async () => {
      try {
        const payload = await protectedJSON<{ transfers?: { id: string; state: string }[] }>(
          controlPath(`/api/control-plane/transfer?_=${Date.now()}`),
        );
        if (!active) return;
        const found = (payload.transfers || []).find((item) => item.id === id);
        if (!found) {
          setPromote(null);
          setPromoteError(t("nodeManager.promoteGone"));
          return;
        }
        setPromote((prev) => (prev && prev.id === id ? { ...prev, state: found.state } : prev));
      } catch {
        // 网络抖动保留上一次可见状态，下一轮继续查。
      }
    };
    void poll();
    const timerId = window.setInterval(() => void poll(), 2000);
    return () => {
      active = false;
      window.clearInterval(timerId);
    };
  }, [promote?.id]);

  const startPromote = async (node: NodeConnection) => {
    const instanceId = String(node.instanceId || "").trim();
    const role = roleOf(node);
    if (!instanceId || (role !== "worker" && role !== "edge")) {
      setPromoteError(t("nodeManager.promoteUnavailable"));
      return;
    }
    // 服务端说不可接管时不要发请求：失败原因已经能在行内读到。
    const reason = blockedReason(node);
    if (reason) {
      setPromoteError(reason);
      return;
    }
    const confirmed = await confirmDialog({
      message: t("nodeManager.promoteConfirm", { name: node.name }),
      confirmLabel: t("nodeManager.promote"),
      danger: true,
    });
    if (!confirmed) return;
    setPromoteBusy(true);
    setPromoteError("");
    setPromoteNotice("");
    try {
      const bindings = await protectedJSON<{ bindings?: { account_id?: string }[] }>(
        controlPath("/api/control-plane/bindings"),
      );
      const accountIds = (bindings.bindings || [])
        .map((binding) => String(binding.account_id || "").trim())
        .filter(Boolean);
      const created = await protectedJSON<{ id?: string; state?: string }>(
        controlPath("/api/control-plane/transfer"),
        {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            to_controller_id: node.name,
            to_instance_id: instanceId,
            target_role: role,
            account_ids: accountIds,
          }),
        },
      );
      if (!created.id) throw new Error("missing transfer id");
      setPromote({ id: created.id, state: created.state || "quiesce", nodeId: node.id });
    } catch (err) {
      setPromoteError(err instanceof Error ? err.message : String(err));
    } finally {
      setPromoteBusy(false);
    }
  };

  const commitPromote = async () => {
    if (!promote) return;
    setPromoteBusy(true);
    setPromoteError("");
    try {
      await protectedJSON<unknown>(
        controlPath(`/api/control-plane/transfer/${encodeURIComponent(promote.id)}/commit`),
        { method: "POST", headers: { "Content-Type": "application/json" }, body: "{}" },
      );
      setPromote(null);
      setPromoteNotice(t("nodeManager.promoteDone"));
      await onRefreshAll?.();
    } catch (err) {
      setPromoteError(err instanceof Error ? err.message : String(err));
    } finally {
      setPromoteBusy(false);
    }
  };

  const cancelPromote = async () => {
    if (!promote) return;
    setPromoteBusy(true);
    setPromoteError("");
    try {
      await protectedJSON<unknown>(
        controlPath(`/api/control-plane/transfer/${encodeURIComponent(promote.id)}/abort`),
        {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ reason: "cancelled from node manager" }),
        },
      );
      setPromote(null);
      setPromoteNotice(t("nodeManager.cancelPromote"));
    } catch (err) {
      setPromoteError(err instanceof Error ? err.message : String(err));
    } finally {
      setPromoteBusy(false);
    }
  };

  return {
    promote,
    promoteBusy,
    promoteError,
    promoteNotice,
    startPromote,
    commitPromote,
    cancelPromote,
  };
}