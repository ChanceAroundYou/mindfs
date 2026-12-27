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
  const entries = new Map(older.map(m => [m.id, m]));
  let changed = false;
  for (const msg of latest) {
    const prev = entries.get(msg.id);
    if (prev && prev.body === msg.body && prev.answer === msg.answer && prev.state === msg.state &&
        prev.seq === msg.seq && prev.at === msg.at && prev.answered_at === msg.answered_at &&
        JSON.stringify(prev.tools) === JSON.stringify(msg.tools)) continue;
    entries.set(msg.id, msg);
    changed = true;
  }
  return changed ? [...entries.values()].sort((a, b) => a.seq - b.seq) : older;
}

export function managedTaskIdentity(pilots: Workspace["pilots"]): string {
  return JSON.stringify([...new Set((pilots ?? []).map(p => p.task_id).filter(Boolean))].sort());
}

export function managedTaskRefreshRequired(prior: { scope: string; key: string } | undefined, scope: string, key: string): boolean {
  return prior?.scope === scope ? prior.key !== key : key !== "[]";
}

export function useProjectWorkspace(root: string, node: string, open: boolean, onManagedTasksChanged?: () => void) {
  const [view, setView] = useState<Workspace>();
  const [history, setHistory] = useState<Exchange[]>([]);
  const [more, setMore] = useState(false);
  const [error, setError] = useState<"load" | "write" | null>(null);
  const [denied, setDenied] = useState<WorkspaceAccessError["reason"]>();
  type Selection = Extract<WorkspaceAction, { action: "select_agent" }>;
  const [queued, setQueued] = useState<Selection>();
  const [failedAction, setFailedAction] = useState<WorkspaceAction["action"]>();
  const [busy, setBusy] = useState(false);
  const [width, setWidth] = useState(40);
  const [sending, setSending] = useState<Exchange>();
  const reading = useRef(0);
  const sequence = useRef(0);
  const writing = useRef(false);
  const attempt = useRef({ text: "", id: "" });
  const project = useRef<string | undefined>(undefined);
  const pilotSnapshot = useRef<{ scope: string; key: string } | undefined>(undefined);
  const resuming = useRef(false);
  const onManagedTasksChangedRef = useRef(onManagedTasksChanged);
  onManagedTasksChangedRef.current = onManagedTasksChanged;
  const refresh = useCallback(
    async (before?: number) => {
      const seq = ++sequence.current;
      reading.current = seq;
      try {
        const next = await fetchWorkspace(root, node, before);
        if (seq !== sequence.current) return;
        setDenied(undefined);
        const changed = next.project_id !== project.current;
        if (changed) {
          setQueued(undefined);
          if (project.current) attempt.current = { text: "", id: "" };
          project.current = next.project_id;
        }
        if (!before) {
          const scope = JSON.stringify([node, root, next.project_id]);
          const key = managedTaskIdentity(next.pilots);
          const prior = pilotSnapshot.current;
          pilotSnapshot.current = { scope, key };
          if (resuming.current || managedTaskRefreshRequired(prior, scope, key)) {
            resuming.current = false;
            onManagedTasksChangedRef.current?.();
          }
        }
        setView(old => before && !changed ? { ...next, session_status: old?.session_status } : next);
        const page = (next.messages ?? []).map(m => ({ ...m, tools: next.tools?.[m.id] }));
        setHistory(items => mergeExchanges(changed ? [] : items, page));
        if (!before) setSending(old => changed || page.some(m => m.id === old?.id) ? undefined : old);
        if (changed || before) setMore(next.messages?.length === 30);
        setError((e) => (e === "load" ? null : e));
      } catch (cause) {
        if (seq !== sequence.current) return;
        setDenied(cause instanceof WorkspaceAccessError ? cause.reason : undefined);
        setError("load");
      } finally {
        if (reading.current === seq) reading.current = 0;
      }
    },
    [root, node],
  );
  // The server can see the active turn even if it is outside the loaded history.
  const stopId = view?.stop_message_id;
  const pending = !!sending || (stopId === undefined
    ? history.some(item => item.state === "received" || item.state === "consumed")
    : Boolean(stopId));
  useEffect(() => {
    if (open && pilotSnapshot.current) resuming.current = true;
  }, [open, root, node]);
  useEffect(() => {
    if (!open) return;
    const sync = () => {
      if (!document.hidden && !writing.current && !reading.current) void refresh();
    };
    const onVisible = () => {
      if (!document.hidden) resuming.current = true;
      sync();
    };
    if (!view || resuming.current) sync();
    const timer = window.setInterval(sync, pending ? 1200 : 20000);
    document.addEventListener("visibilitychange", onVisible);
    return () => {
      window.clearInterval(timer);
      document.removeEventListener("visibilitychange", onVisible);
    };
  }, [open, pending, refresh]);

  useEffect(() => () => { sequence.current++; }, []);

  const apply = async (action: WorkspaceAction) => {
    if (!view || writing.current || error === "load") return;
    writing.current = true;
    setBusy(true);
    const token = view.token;
    try {
      if (!token) return;
      sequence.current++;
      if (action.action === "message") {
        setSending({ id: action.request_id, body: action.body, state: "sending",
          seq: (history[history.length - 1]?.seq || 0) + 1, at: new Date().toISOString() });
      }
      const id = await updateWorkspace(root, node, token, action);
      if (action.action === "message") {
        attempt.current = { text: "", id: "" };
        setSending(old => old ? { ...old, id: id || old.id, state: "received" } : undefined);
        setError(null);
        void refresh().finally(() => {
          if (!id) setSending(prev => prev?.id === action.request_id ? undefined : prev);
        });
        return true;
      }
      setError(null);
      await refresh();
      return true;
    } catch {
      if (action.action === "message") setSending(undefined);
      setFailedAction(action.action);
      setError("write");
      await refresh();
    } finally {
      writing.current = false;
      setBusy(false);
    }
  };
  // Keep the SDK that owns the current turn alive. Never apply a queued
  // selection to a new binding or overwrite a newer choice on another client.
  const [basis, setBasis] = useState<string>();
  const modelKey = JSON.stringify([view?.project_id, view?.session_key, view?.model, view?.effort]);
  const selectNext = (agent: string, model: string, effort?: string) => {
    const change: Selection = { action: "select_agent", agent, model, effort };
    // Effort changes on the active model affect future snapshots only. Save
    // them now: consecutive event turns may never expose an idle interval.
    if (effort !== undefined && view?.model.trim() === [agent, model].filter(Boolean).join(" ")) {
      setQueued(undefined);
      return void apply(change);
    }
    if (!pending) return void apply(change);
    setBasis(modelKey);
    setQueued(change);
  };
  useEffect(() => {
    if (!queued || busy || writing.current || error === "load" || !open) return;
    if (basis !== modelKey) {
      setQueued(undefined);
      return;
    }
    if (pending) return;
    setQueued(undefined);
    void apply(queued);
  }, [basis, queued, modelKey, busy, error, open, pending, view]);
  const stop = async () => {
    if (stopId) await apply({ action: "stop", message_id: stopId });
  };
  const send = async (message: string) => {
    const text = message;
    if (!text.trim()) return;
    if (text !== attempt.current.text) attempt.current = { text, id: createRequestId("project") };
    if (!await apply({ action: "message", body: text, request_id: attempt.current.id })) {
      throw new Error("Project Router"); // ActionBar keeps the editor contents on rejection.
    }
  };
  return {
    view,
    selectNext, queued, failedAction, cancelNext: () => setQueued(undefined),
    mobileEnterKeySends: loadMobileEnterKeySends(),
    sendShortcut: loadSendShortcut(),
    history, sending,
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
