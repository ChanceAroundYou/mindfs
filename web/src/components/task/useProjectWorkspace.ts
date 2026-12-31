import { loadSendShortcut } from "../../services/prefs/sendShortcut";
import { loadMobileEnterKeySends } from "../../app/appStorage";
import { useCallback, useEffect, useRef, useState } from "react";
import {
  fetchWorkspace,
  fetchWorkspaceSnapshot,
  WorkspaceAccessError,
  updateWorkspace,
  type Workspace,
  type WorkspaceAction,
  type WorkspaceSnapshot,
  type Exchange,
} from "../../services/task/projectWorkspace";
import type { KanbanTask } from "../../shared/taskTypes";
import { sessionService } from "../../services/session";
import { currentUser } from "../../services/net/authGate";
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
    const settled = msg.phase === "unknown" || msg.phase === "failed" || !!msg.answer || msg.state === "stopped";
    const tools = msg.tools ?? prev?.tools;
    const calls = settled && tools?.some(call => call.status === "running")
      ? tools.map(call => call.status === "running" ? { ...call, status: "unknown" } : call)
      : tools;
    if (prev && prev.kind === msg.kind && prev.body === msg.body && prev.answer === msg.answer && prev.state === msg.state &&
        prev.seq === msg.seq && prev.at === msg.at && prev.answered_at === msg.answered_at &&
        prev.phase === msg.phase && prev.started_at === msg.started_at && prev.failure_code === msg.failure_code &&
        (prev.tools === calls || JSON.stringify(prev.tools) === JSON.stringify(calls))) continue;
    entries.set(msg.id, calls === msg.tools ? msg : { ...msg, tools: calls });
    changed = true;
  }
  return changed ? [...entries.values()].sort((a, b) => a.seq - b.seq) : older;
}

// The tool map belongs to this page's snapshot. Never append orphan calls
// to the tail or reuse a different page's tool map.
function pageMessages(view: Workspace) {
  return (view.messages ?? []).map(m => ({ ...m, tools: view.tools?.[m.id] }));
}

function pageCursor(view: Workspace) {
  // Older nodes report only the 30-row window. A server-supplied zero is final.
  return view.next_before ?? (view.messages?.length === 30 ? view.messages[0].seq : 0);
}

export function awaitingReply(item: Exchange) {
  return item.kind !== "delivery" && !item.answer && item.phase !== "unknown" && item.phase !== "failed" && (item.state === "received" || item.state === "consumed");
}

export type LatestReplyNotice = "provider_unavailable" | "unknown" | "failed";

/** Classify only the newest user message; old paged rows must not keep a warning alive. */
export function latestReplyNotice(history: Exchange[], running = false): LatestReplyNotice | undefined {
  const userHistory = history.filter(item => item.kind !== "delivery");
  if (running || !userHistory.length) return undefined;
  const latest = userHistory.reduce((current, item) => item.seq > current.seq ? item : current);
  if (latest.answer) return undefined;
  if (latest.phase === "failed" || latest.state === "failed") return "failed";
  if (latest.phase !== "unknown") return undefined;
  return latest.failure_code === "provider_unavailable" ? "provider_unavailable" : "unknown";
}

export async function readChatWindow(
  read: (before?: number) => Promise<Workspace>, project: string | undefined, loaded: Exchange[], before?: number, stoppedId?: string,
) {
  let view = await read(before);
  if (before && view.project_id !== project) {
    view = await read();
    before = undefined;
  }
  const prior = view.project_id === project ? loaded : [];
  const incoming = pageMessages(view);
  let cursor = pageCursor(view);
  if (before && (!Number.isSafeInteger(cursor) || cursor < 0 || cursor >= before)) {
    throw new Error("invalid history cursor");
  }
  // A reconnect may span several pages. Revisit the oldest unanswered
  // exchange too, since its answer updates the original row in place.
  const target = prior.find(m => m.id === stoppedId || awaitingReply(m)) ?? prior[prior.length - 1];
  while (!before && target && cursor > target.seq) {
    const page = await read(cursor);
    if (page.project_id !== view.project_id) throw new Error("project changed during history read");
    const next = pageCursor(page);
    if (next >= cursor) throw new Error("invalid history cursor");
    incoming.push(...pageMessages(page));
    cursor = next;
  }
  // A tail refresh must not reset the pagination boundary of a longer window.
  const nextBefore = before || !prior.length || cursor <= prior[0].seq ? cursor : undefined;
  return { view, history: mergeExchanges(prior, incoming), nextBefore };
}

export function managedTaskIdentity(tasks: Workspace["managed_tasks"]): string {
  const byID = new Map((tasks ?? []).filter(item => item.task_id).map(item => [item.task_id, item]));
  return JSON.stringify([...byID.values()].sort((a, b) => a.task_id.localeCompare(b.task_id)));
}

export function managedTaskRefreshRequired(prior: { scope: string; key: string } | undefined, scope: string, key: string): boolean {
  return prior?.scope === scope ? prior.key !== key : key !== "[]";
}

function workspaceScope(root: string, node: string) {
  const user = currentUser();
  return JSON.stringify([user?.id, user?.username, node, root]);
}

export function useProjectWorkspace(root: string, node: string, open: boolean, onManagedTasksChanged?: () => void) {
  const [rawView, setView] = useState<Workspace>();
  const [rawHistory, setHistory] = useState<Exchange[]>([]);
  const [nextBefore, setNextBefore] = useState(0);
  const loaded = useRef<Exchange[]>([]);
  const latestSnapshot = useRef<{ scope: string; snapshot: WorkspaceSnapshot } | undefined>(undefined);
  const scope = workspaceScope(root, node);
  const inScope = latestSnapshot.current?.scope === scope;
  const view = inScope ? rawView : undefined;
  const history = inScope ? rawHistory : [];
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
  const managedTaskSnapshot = useRef<{ scope: string; key: string } | undefined>(undefined);
  const resuming = useRef(false);
  const onManagedTasksChangedRef = useRef(onManagedTasksChanged);
  onManagedTasksChangedRef.current = onManagedTasksChanged;
  const refresh = useCallback(
    async (before?: number, stoppedId?: string, navigationOnly = false) => {
      if (scope !== workspaceScope(root, node)) return false;
      const seq = ++sequence.current;
      reading.current = seq;
      try {
        const cached = latestSnapshot.current;
        let head: WorkspaceSnapshot | undefined;
        const result = await readChatWindow(async cursor => {
          if (seq !== sequence.current) throw new Error("superseded read");
          if (cursor) return fetchWorkspace(root, node, cursor);
          const base = cached?.scope === scope ? cached.snapshot : null;
          head = await fetchWorkspaceSnapshot(root, node, undefined, base);
          return head.view;
        }, cached?.scope === scope ? project.current : undefined, cached?.scope === scope ? loaded.current : [], before, stoppedId);
        const next = result.view;
        if (seq !== sequence.current || scope !== workspaceScope(root, node)) return false;
        if (head) latestSnapshot.current = { scope, snapshot: head };
        setDenied(undefined);
        const changed = cached?.scope !== scope || next.project_id !== project.current;
        if (changed) {
          setQueued(undefined);
          if (project.current) attempt.current = { text: "", id: "" };
          project.current = next.project_id;
        }
        if (!before) {
          const scope = JSON.stringify([node, root, next.project_id]);
          const key = managedTaskIdentity(next.managed_tasks);
          const prior = managedTaskSnapshot.current;
          managedTaskSnapshot.current = { scope, key };
          if (resuming.current || managedTaskRefreshRequired(prior, scope, key)) {
            resuming.current = false;
            onManagedTasksChangedRef.current?.();
          }
        }
        setView(old => before && !changed ? { ...next, session_status: old?.session_status } : next);
        loaded.current = result.history;
        setHistory(result.history);
        if (changed || !before) {
          setSending(old => changed || result.history.some(m => m.id === old?.id) ? undefined : old);
        }
        if (result.nextBefore !== undefined) setNextBefore(result.nextBefore);
        setError((e) => (e === "load" ? null : e));
        return !before || !changed;
      } catch (cause) {
        if (seq !== sequence.current || scope !== workspaceScope(root, node)) return false;
        if (navigationOnly && !(cause instanceof WorkspaceAccessError)) return false;
        setDenied(cause instanceof WorkspaceAccessError ? cause.reason : undefined);
        setError("load");
        return false;
      } finally {
        if (reading.current === seq) reading.current = 0;
      }
    },
    [root, node, scope],
  );
  // The server can see the active turn even if it is outside the loaded history.
  // Keep the real occupied state for polling and model selection. Only a
  // user turn may own the viewer's waiting row, receipt and stop control.
  const target = view?.stop_message_id;
  const stopId = view?.internal_turn ? undefined : target;
  const targeted = history.find(item => item.id === target);
  const legacyPending = target === undefined ? history.some(awaitingReply) : Boolean(target && (!targeted || awaitingReply(targeted)));
  const pending = !!sending || (view?.reply_pending ?? legacyPending);
  const occupied = pending || !!view?.internal_turn;
  useEffect(() => {
    if (open && managedTaskSnapshot.current) resuming.current = true;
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
    if (!view || resuming.current || latestSnapshot.current?.scope !== scope) sync();
    const timer = window.setInterval(sync, occupied ? 1200 : 20000);
    let eventTimer: number | undefined;
    const syncFromEvent = () => {
      eventTimer ??= window.setTimeout(() => { eventTimer = undefined; sync(); }, 150);
    };
    const unsubscribe = sessionService.dispatcher.subscribeEvents(event => {
      if (event.type === "ws.reconnected") {
        const switched = event.payload?.switchedNode;
        if (!switched || switched === node) syncFromEvent();
        return;
      }
      if (event.type !== "task.updated" && event.type !== "session.done") return;
      const payload = event.payload;
      if (payload?.root_id !== root || (payload._nodeId || payload.nodeId) !== node) return;
      if (event.type === "session.done" && event.sessionKey !== latestSnapshot.current?.snapshot.view.session_key) return;
      syncFromEvent();
    });
    document.addEventListener("visibilitychange", onVisible);
    return () => {
      unsubscribe();
      window.clearTimeout(eventTimer);
      window.clearInterval(timer);
      document.removeEventListener("visibilitychange", onVisible);
    };
  }, [open, occupied, refresh, root, node, scope]);

  useEffect(() => () => { sequence.current++; reading.current = 0; }, [scope]);

  const apply = async (action: WorkspaceAction) => {
    if (!view || scope !== workspaceScope(root, node) || writing.current || error === "load") return;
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
      if (scope !== workspaceScope(root, node)) return;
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
      await refresh(undefined, action.action === "stop" ? action.message_id : undefined);
      return true;
    } catch {
      if (scope !== workspaceScope(root, node)) return;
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
  const modelKey = JSON.stringify([view?.project_id, view?.session_key, view?.model, view?.effort, view?.fast_service]);
  const selectNext = (agent: string, model: string, settings: Pick<Selection, "effort" | "fast_service"> = {}) => {
    const change: Selection = { action: "select_agent", agent, model, ...settings };
    // Settings on the active model affect future snapshots only. Save them
    // immediately even when consecutive event turns never go idle.
    const active = view?.model.trim() === [agent, model].filter(Boolean).join(" ");
    if (active && (settings.effort !== undefined || settings.fast_service !== undefined)) {
      setQueued(undefined);
      return void apply(change);
    }
    if (queued?.agent === agent) {
      if (queued.fast_service) change.fast_service ??= queued.fast_service;
      if (queued.model === model && queued.effort !== undefined) change.effort ??= queued.effort;
    }
    if (!pending && !view?.internal_turn) return void apply(change);
    setBasis(modelKey);
    setQueued(change);
  };
  useEffect(() => {
    if (!queued || busy || writing.current || error === "load" || !open) return;
    if (basis !== modelKey) {
      setQueued(undefined);
      return;
    }
    if (pending || view?.internal_turn) return;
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
    nextBefore,
    width,
    setWidth,
    awaiting: !!sending || (pending && !view?.internal_turn),
    replyPending: pending,
    stopId,
    error,
    denied,
    busy,
    refresh,
    apply,
    stop,
    send,
  };
}
