// 会话「工作区」面板的状态与副作用。视图只调用这里，不碰 services（仓库三层边界）。
import { useCallback, useEffect, useRef, useState } from "react";
import * as api from "../services/session/sessionWorktreeApi";
import { mergeWorkDirIntoState } from "./sessionWorktreeWorkDir";

// 视图只从 hook 取类型，不直接 import services（三层边界）。
export type {
  SessionWorktreeActionInput,
  SessionWorktreeItem,
  SessionWorktreeOwner,
  SessionWorktreeState,
} from "../services/session/sessionWorktreeApi";

export type SessionWorktreeControl = {
  rootId: string;
  sessionKey: string;
  nodeId?: string;
  /** 面板是否打开。关着时不拉数据，避免每个会话标题栏都发一次请求。 */
  enabled: boolean;
  /** 快照里的会话 cwd；外部 repoint 会经 WS session.meta.updated 推进它。 */
  workDir?: string;
};

export function useSessionWorktree({ rootId, sessionKey, nodeId, enabled, workDir }: SessionWorktreeControl) {
  const [state, setState] = useState<api.SessionWorktreeState | null>(null);
  const [loading, setLoading] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [errorFiles, setErrorFiles] = useState<string[]>([]);
  const reqSeq = useRef(0);

  const reload = useCallback(async () => {
    if (!rootId || !sessionKey) return;
    const seq = ++reqSeq.current;
    setLoading(true);
    setError("");
    setErrorFiles([]);
    try {
      const next = await api.fetchSessionWorktree(rootId, sessionKey, nodeId);
      if (seq === reqSeq.current) setState(next);
    } catch (err) {
      if (seq === reqSeq.current) {
        const detail = api.describeWorktreeError(err);
        setError(detail.message);
        setErrorFiles(detail.files);
      }
    } finally {
      if (seq === reqSeq.current) setLoading(false);
    }
  }, [rootId, sessionKey, nodeId]);

  useEffect(() => {
    if (enabled) void reload();
  }, [enabled, reload]);

  // 面板打开期间，外部 repoint（另一个客户端 / 看板）只会经 WS session.meta.updated
  // 推进快照里的 work_dir。变化时先把已知新值并进当前快照，再整份重拉 —— 否则面板会
  // 一直显示打开那一刻的旧目录。初始值只记基线，不重复发请求（挂载时上面的 effect 拉）。
  const lastWorkDirKey = useRef(`${rootId}\u0000${sessionKey}\u0000${workDir ?? ""}`);
  useEffect(() => {
    const key = `${rootId}\u0000${sessionKey}\u0000${workDir ?? ""}`;
    if (lastWorkDirKey.current === key) return;
    lastWorkDirKey.current = key;
    if (!enabled) return;
    setState((previous) => mergeWorkDirIntoState(previous, workDir));
    void reload();
  }, [rootId, sessionKey, workDir, enabled, reload]);

  const run = useCallback(
    async (body: api.SessionWorktreeActionInput): Promise<boolean> => {
      if (!rootId || !sessionKey) return false;
      setBusy(true);
      setError("");
      setErrorFiles([]);
      try {
        const out = await api.applySessionWorktreeAction(rootId, sessionKey, body, nodeId);
        setState(out.state);
        return true;
      } catch (err) {
        const detail = api.describeWorktreeError(err);
        setError(detail.message);
        setErrorFiles(detail.files);
        return false;
      } finally {
        setBusy(false);
      }
    },
    [rootId, sessionKey, nodeId],
  );

  return {
    state,
    loading,
    busy,
    error,
    errorFiles,
    reload,
    run,
    clearError: () => {
      setError("");
      setErrorFiles([]);
    },
  };
}