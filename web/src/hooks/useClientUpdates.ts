import { useCallback, useEffect, useRef, useState } from "react";

import { useI18n } from "../i18n/index";
import { confirmDialog } from "../services/dialog";
import {
  fetchClientVersionRows,
  installClientUpdate,
  type ClientVersionRow,
} from "../services/update/clientUpdates";

export type { ClientVersionRow };

/**
 * 关于页的客户端版本列表：各节点的版本（/health）与更新状态（controller/edge
 * 的 /api/app/update），以及触发某个节点的在线更新。
 *
 * 探测是并发且按节点隔离的：某台机器离线只让那一行变成「不可达」，不阻断其余行。
 */
export function useClientUpdates() {
  const { t } = useI18n();
  const [rows, setRows] = useState<ClientVersionRow[]>([]);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");
  const [busyNodeId, setBusyNodeId] = useState("");
  const aliveRef = useRef(true);

  useEffect(() => {
    aliveRef.current = true;
    return () => {
      aliveRef.current = false;
    };
  }, []);

  const refresh = useCallback(async () => {
    setLoading(true);
    setError("");
    try {
      const next = await fetchClientVersionRows();
      if (aliveRef.current) setRows(next);
    } catch (e) {
      if (aliveRef.current) {
        setError(e instanceof Error ? e.message : String(e));
      }
    } finally {
      if (aliveRef.current) setLoading(false);
    }
  }, []);

  useEffect(() => {
    void refresh();
  }, [refresh]);

  const install = useCallback(
    async (row: ClientVersionRow) => {
      if (!row.hasUpdate || !row.canInstall || busyNodeId) return;
      const target = row.latestVersion ? `v${row.latestVersion}` : t("update.newVersion");
      const confirmed = await confirmDialog({
        message: t("update.confirmInstall", { target }),
        confirmLabel: t("update.install"),
      });
      if (!confirmed) return;
      setBusyNodeId(row.nodeId);
      setError("");
      try {
        await installClientUpdate(row.nodeId);
        if (!aliveRef.current) return;
        setRows((prev) =>
          prev.map((item) =>
            item.nodeId === row.nodeId ? { ...item, hasUpdate: false } : item,
          ),
        );
      } catch (e) {
        if (aliveRef.current) {
          setError(
            t("clientUpdate.failed", {
              name: row.name,
              error: e instanceof Error ? e.message : String(e),
            }),
          );
        }
      } finally {
        if (aliveRef.current) setBusyNodeId("");
      }
    },
    [busyNodeId, t],
  );

  return { rows, loading, error, busyNodeId, refresh, install };
}