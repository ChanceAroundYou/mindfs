import { useCallback, useEffect, useRef, useState } from "react";
import {
  fetchWorkspace,
  updateWorkspace,
  type Workspace,
  type WorkspaceAction,
  type Exchange,
  type Plan,
} from "../../services/task/projectWorkspace";
import type { KanbanTask } from "../../shared/taskTypes";
import { createRequestId } from "../../services/session/sessionIdentifiers";
import { confirmDialog } from "../../services/dialog";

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
  const [draft, setDraft] = useState("");
  const [plan, setPlan] = useState<Plan & { token: string }>();
  const [error, setError] = useState<"load" | "write" | null>(null);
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
        const changed = next.project_id !== project.current;
        if (changed) {
          project.current = next.project_id;
          setDraft("");
          setPlan(undefined);
          attempt.current = { text: "", id: "" };
        }
        setView(next);
        setHistory((items) => mergeExchanges(changed ? [] : items, next.messages ?? []));
        if (changed || before) setMore(next.messages?.length === 30);
        setError((e) => (e === "load" ? null : e));
      } catch {
        if (seq === sequence.current) setError("load");
      }
    },
    [root, node],
  );
  const pending = history.some((item) => item.state === "received" || item.state === "consumed");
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

  const apply = async (action: WorkspaceAction, prompt?: string) => {
    if (!view || writing.current || error === "load") return;
    writing.current = true;
    setBusy(true);
    const token = action.action === "save" ? plan?.token : view.token;
    try {
      if (!token || (prompt && !(await confirmDialog({ message: prompt, danger: true })))) return;
      sequence.current++;
      await updateWorkspace(root, node, token, action);
      if (action.action === "message") {
        setDraft("");
        attempt.current = { text: "", id: "" };
      }
      if (action.action === "save") setPlan(undefined);
      setError(null);
      await refresh();
    } catch {
      setError("write");
      await refresh();
    } finally {
      writing.current = false;
      setBusy(false);
    }
  };
  const send = () => {
    const text = draft.trim();
    if (!text) return;
    if (text !== attempt.current.text) attempt.current = { text, id: createRequestId("project") };
    void apply({ action: "message", body: text, request_id: attempt.current.id });
  };
  const save = () => {
    if (plan) void apply({ action: "save", goal: plan.goal, stage: plan.stage, roadmap: plan.roadmap });
  };
  return {
    view,
    draft,
    setDraft,
    history,
    more,
    plan,
    setPlan,
    width,
    setWidth,
    pending,
    error,
    busy,
    refresh,
    apply,
    send,
    save,
  };
}
