import { useEffect, useRef, useState } from "react";
import * as api from "../services/session/sessionWakeApi";

// 此 hook 由会话身份 key 挂载，关闭菜单或切换会话时丢弃未完成的响应。
export function useSessionWake(root: string, key: string, nodeId?: string) {
  const active = useRef(false);
  const [wake, setWake] = useState<api.SessionWake | null>(null);
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  useEffect(() => {
    let current = true;
    active.current = true;
    void api.fetchSessionWake(root, key, nodeId).then(value => {
      if (current) setWake(value);
    }).catch(err => {
      if (current) setError(String(err instanceof Error ? err.message : err));
    }).finally(() => { if (current) setLoading(false); });
    return () => { current = false; active.current = false; };
  }, [root, key, nodeId]);
  const cancel = async (id: string) => {
    setBusy(true);
    setError("");
    try {
      const value = await api.cancelSessionWake(root, key, id, nodeId);
      if (active.current) setWake(value);
    } catch (err) {
      if (active.current) setError(String(err instanceof Error ? err.message : err));
    } finally { if (active.current) setBusy(false); }
  };
  return { wake, loading, busy, error, cancel };
}
