import { loadSendShortcut } from "../../services/prefs/sendShortcut";
import { loadMobileEnterKeySends } from "../../app/appStorage";
import { useCallback, useEffect, useRef, useState } from "react";
import {
  fetchWorkspace,
  WorkspaceAccessError,
  updateWorkspace,
  type Workspace,
  type WorkspaceAction,
  type Exchange,
} from "../../services/task/projectWorkspace";
import type { KanbanTask } from "../../shared/taskTypes";
import { createRequestId } from "../../services/session/sessionIdentifiers";


export function projectCounts(root: string, tasks: KanbanTask[]) {
  const items = tasks.filter((x) => x.root_id === root && !x.archived_at && x.status !== "cancelled");
  return {
    total: items.length,
    done: items.filter((x) => x.status === "success").length,
    running: items.filter((x) => x.status === "running").length,
    waiting: items.filter((x) => x.pending_asks?.length || (x.status === "pending" && x.started_at)).length,
  };
}

export function mergeExchanges(older: Exchange[], latest: Exchange[]) {
  return [...new Map([...older, ...latest].map((m) => [m.id, m])).values()].sort((a, b) => a.seq - b.seq);
}

export function useProjectWorkspace(root: string, node: string, open: boolean) {
  const [view, setView] = useState<Workspace>();
  const [history, setHistory] = useState<Exchange[]>([]);
  const [more, setMore] = useState(false);
  const [error, setError] = useState<"load" | "write" | null>(null);
  const [denied, setDenied] = useState<WorkspaceAccessError["reason"]>();
  const [busy, setBusy] = useState(false);
  const [width, setWidth] = useState(40);
  const sequence = useRef(0);
  const writing = useRef(false);
  const attempt = useRef({ text: "", id: "" });
  const project = useRef<string | undefined>(undefined);
  const refresh = useCallback(
    async (before?: number) => {
      const seq = ++sequence.current;
      try {
        const next = await fetchWorkspace(root, node, before);
        if (seq !== sequence.current) return;
        setDenied(undefined);
        const changed = next.project_id !== project.current;
        if (changed) {
          if (project.current) attempt.current = { text: "", id: "" };
          project.current = next.project_id;
        }
        setView(old => before && !changed ? { ...next, session_status: old?.session_status } : next);
        setHistory((items) => mergeExchanges(changed ? [] : items, next.messages ?? []));
        if (changed || before) setMore(next.messages?.length === 30);
        setError((e) => (e === "load" ? null : e));
      } catch (cause) {
        if (seq !== sequence.current) return;
        setDenied(cause instanceof WorkspaceAccessError ? cause.reason : undefined);
        setError("load");
      }
    },
    [root, node],
  );
  // The server can see the active turn even if it is outside the loaded history.
  const stopId = view?.stop_message_id;
  const pending = stopId === undefined
    ? history.some(item => item.state === "received" || item.state === "consumed")
    : Boolean(stopId);
  useEffect(() => {
    if (!open) return;
    const sync = () => {
      if (!document.hidden && !writing.current) void refresh();
    };
    sync();
    const timer = window.setInterval(sync, pending ? 3000 : 20000);
    document.addEventListener("visibilitychange", sync);
    return () => {
      sequence.current++;
      window.clearInterval(timer);
      document.removeEventListener("visibilitychange", sync);
    };
  }, [open, pending, refresh]);

  const apply = async (action: WorkspaceAction) => {
    if (!view || writing.current || error === "load") return;
    writing.current = true;
    setBusy(true);
    const token = view.token;
    try {
      if (!token) return;
      sequence.current++;
      await updateWorkspace(root, node, token, action);
      if (action.action === "message") {
        attempt.current = { text: "", id: "" };
      }
      setError(null);
      await refresh();
      return true;
    } catch {
      setError("write");
      await refresh();
    } finally {
      writing.current = false;
      setBusy(false);
    }
  };
  const stop = async () => {
    if (stopId) await apply({ action: "stop", message_id: stopId });
  };
  const send = async (message: string) => {
    const text = message.trim();
    if (!text) return;
    if (text !== attempt.current.text) attempt.current = { text, id: createRequestId("project") };
    if (!await apply({ action: "message", body: text, request_id: attempt.current.id })) {
      throw new Error("Project Router"); // ActionBar keeps the editor contents on rejection.
    }
  };
  return {
    view,
    mobileEnterKeySends: loadMobileEnterKeySends(),
    sendShortcut: loadSendShortcut(),
    history,
    more,
    width,
    setWidth,
    pending,
    error,
    denied,
    busy,
    refresh,
    apply,
    stop,
    send,
  };
}
