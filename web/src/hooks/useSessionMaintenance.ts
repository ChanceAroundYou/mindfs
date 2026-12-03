// 会话维护的状态与副作用。视图只调用这里，不碰 services（仓库三层边界）。
//
// 维护与体检都只处理当前会话：打开时必须带 sessionKey，诊断只读这一条会话的转录，
// 不再扫描项目或全库的其它会话。
import { useCallback, useEffect, useMemo, useState } from "react";
import * as api from "../services/session/sessionMaintenanceApi";
import {
  SESSION_HEALTH_EVENT,
  SESSION_MAINTENANCE_EVENT,
  type MaintenanceCleanResult,
  type MaintenanceReport,
  type MaintenanceRescuePreview,
  type MaintenanceRescueResult,
  type MaintenanceRestoreResult,
  type SessionMaintenanceTarget,
} from "../shared/sessionMaintenance";

export type SessionMaintenanceMode = "session" | "health";

export type SessionMaintenanceOptions = {
  mode?: SessionMaintenanceMode;
};

type BusyKind = "diagnose" | "images" | "purge" | "rescue" | "restore" | null;

function errorText(error: unknown): string {
  if (error instanceof Error) return error.message;
  return String(error);
}

export function useSessionMaintenance(options: SessionMaintenanceOptions = {}) {
  const mode = options.mode ?? "session";

  const [target, setTarget] = useState<SessionMaintenanceTarget | null>(null);
  const [report, setReport] = useState<MaintenanceReport | null>(null);
  const [lastClean, setLastClean] = useState<MaintenanceCleanResult[]>([]);
  const [rescuePreview, setRescuePreview] = useState<MaintenanceRescuePreview[] | null>(null);
  const [rescueResult, setRescueResult] = useState<MaintenanceRescueResult[] | null>(null);
  const [restoreResult, setRestoreResult] = useState<MaintenanceRestoreResult[] | null>(null);
  const [busy, setBusy] = useState<BusyKind>(null);
  const [error, setError] = useState<string | null>(null);

  // 两个入口都以事件通知，detail 必须带当前会话身份；没有身份就不开面板。
  useEffect(() => {
    const eventName = mode === "session" ? SESSION_MAINTENANCE_EVENT : SESSION_HEALTH_EVENT;
    const onOpen = (event: Event) => {
      const detail = (event as CustomEvent<SessionMaintenanceTarget>).detail;
      if (!detail?.sessionKey) return;
      setTarget(detail);
      setReport(null);
      setLastClean([]);
      setRescuePreview(null);
      setRescueResult(null);
      setRestoreResult(null);
      setError(null);
    };
    window.addEventListener(eventName, onOpen);
    return () => window.removeEventListener(eventName, onOpen);
  }, [mode]);

  const reload = useCallback(async () => {
    if (!target?.sessionKey) return;
    setBusy("diagnose");
    setError(null);
    try {
      const diagnose = await api.fetchMaintenanceDiagnose(
        target.rootId,
        target.nodeId,
        target.sessionKey,
      );
      setReport(diagnose);
    } catch (cause) {
      setError(errorText(cause));
    } finally {
      setBusy(null);
    }
  }, [target?.rootId, target?.nodeId, target?.sessionKey]);

  useEffect(() => {
    if (target?.sessionKey) void reload();
  }, [target?.sessionKey, reload]);

  const close = useCallback(() => {
    setTarget(null);
    setReport(null);
    setLastClean([]);
    setRescuePreview(null);
    setRescueResult(null);
    setRestoreResult(null);
    setError(null);
  }, []);

  const cleanImages = useCallback(
    async (sessionKey: string, rootId?: string) => {
      setBusy("images");
      setError(null);
      try {
        const results = await api.cleanSessionImages(sessionKey, rootId, target?.nodeId);
        setLastClean(results);
        await reload();
        return results;
      } catch (cause) {
        setError(errorText(cause));
        return [];
      } finally {
        setBusy(null);
      }
    },
    [target?.nodeId, reload],
  );

  const purgeEmpty = useCallback(
    async (sessionKey: string, rootId?: string) => {
      setBusy("purge");
      setError(null);
      try {
        const results = await api.purgeEmptySession(sessionKey, rootId, target?.nodeId);
        setLastClean(results);
        await reload();
        return results;
      } catch (cause) {
        setError(errorText(cause));
        return [];
      } finally {
        setBusy(null);
      }
    },
    [target?.nodeId, reload],
  );

  /** 预览始终只读；界面必须先拿到这份账，才允许点执行。 */
  const previewRescue = useCallback(
    async (sessionKey: string, rootId?: string) => {
      setBusy("rescue");
      setError(null);
      setRestoreResult(null);
      try {
        const preview = await api.previewSessionRescue(sessionKey, rootId, target?.nodeId);
        setRescuePreview(preview);
        return preview;
      } catch (cause) {
        setError(errorText(cause));
        setRescuePreview(null);
        return null;
      } finally {
        setBusy(null);
      }
    },
    [target?.nodeId],
  );

  const rescue = useCallback(
    async (sessionKey: string, rootId?: string) => {
      setBusy("rescue");
      setError(null);
      try {
        const results = await api.rescueSession(sessionKey, rootId, target?.nodeId);
        setRescueResult(results);
        setRescuePreview(null);
        await reload();
        return results;
      } catch (cause) {
        setError(errorText(cause));
        return [];
      } finally {
        setBusy(null);
      }
    },
    [target?.nodeId, reload],
  );

  const restore = useCallback(
    async (sessionKey: string, rootId?: string) => {
      setBusy("restore");
      setError(null);
      try {
        const results = await api.restoreSessionBackup(sessionKey, rootId, target?.nodeId);
        setRestoreResult(results);
        await reload();
        return results;
      } catch (cause) {
        setError(errorText(cause));
        return [];
      } finally {
        setBusy(null);
      }
    },
    [target?.nodeId, reload],
  );

  /** 取消预览只是丢掉这份账，不触碰任何文件。 */
  const clearRescuePreview = useCallback(() => setRescuePreview(null), []);

  const canRepoint = useMemo(() => api.canRepointSession(target), [target]);

  return {
    mode,
    open: !!target,
    target,
    report,
    lastClean,
    rescuePreview,
    rescueResult,
    restoreResult,
    busy,
    error,
    canRepoint,
    close,
    reload,
    cleanImages,
    purgeEmpty,
    previewRescue,
    rescue,
    restore,
    clearRescuePreview,
  };
}

export type SessionMaintenanceController = ReturnType<typeof useSessionMaintenance>;