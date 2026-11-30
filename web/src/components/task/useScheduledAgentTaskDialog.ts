import { useEffect, useMemo, useRef, useState } from "react";
import {
  createScheduledAgentTask,
  deleteScheduledAgentTask,
  fetchPublishedWorkflowVersions,
  fetchScheduledAgentTasks,
  runScheduledAgentTask,
  updateScheduledAgentTask,
} from "../../services/scheduledTasks";
import type { PublishedWorkflowVersion } from "../../services/scheduledTasks";
import { hasRunnableWorkflow, type ScheduledAgentTask } from "../../shared/scheduledTaskTypes";
import { useI18n } from "../../i18n/index";
import { confirmDialog } from "../../services/dialog";
import { emptyForm, taskToForm, type FormState } from "./scheduledTaskUtils";
import type { AgentStatus } from "../../services/agents";

type DialogView = "list" | "create" | "edit";
type WorkflowFormState = FormState & { workflow_id: string; workflow_version_id: string };

function withWorkflowFields(form: FormState): WorkflowFormState {
  return { ...form, workflow_id: "", workflow_version_id: "" };
}

function taskToWorkflowForm(task: ScheduledAgentTask): WorkflowFormState {
  return {
    ...taskToForm(task),
    workflow_id: task.workflow_id || "",
    workflow_version_id: task.workflow_version_id || "",
  };
}

export function useScheduledAgentTaskDialog({
  open,
  rootId,
  agents,
}: {
  open: boolean;
  rootId?: string | null;
  agents: AgentStatus[];
}) {
  const { t } = useI18n();
  const [view, setView] = useState<DialogView>("list");
  const [tasks, setTasks] = useState<ScheduledAgentTask[]>([]);
  const [selected, setSelected] = useState<ScheduledAgentTask | null>(null);
  const [form, setForm] = useState<WorkflowFormState>(withWorkflowFields(emptyForm()));
  const [publishedVersions, setPublishedVersions] = useState<PublishedWorkflowVersion[]>([]);
  const [versionsError, setVersionsError] = useState("");
  const [loading, setLoading] = useState(false);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");
  const [runningTaskId, setRunningTaskId] = useState<string | null>(null);
  const dialogBodyRef = useRef<HTMLDivElement | null>(null);

  const defaultAgent = useMemo(
    () => agents.find((item) => item.available)?.name || agents[0]?.name || "",
    [agents],
  );

  const loadTasks = async () => {
    if (!rootId) return;
    setLoading(true);
    setError("");
    try {
      setTasks(await fetchScheduledAgentTasks(rootId));
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setLoading(false);
    }
  };

  useEffect(() => {
    if (!open) return;
    setView("list");
    setSelected(null);
    setForm(withWorkflowFields(emptyForm(defaultAgent)));
    void loadTasks();
  }, [open, rootId, defaultAgent]);

  useEffect(() => {
    if (!open) return;
    let cancelled = false;
    setVersionsError("");
    fetchPublishedWorkflowVersions()
      .then((items) => { if (!cancelled) setPublishedVersions(items); })
      .catch((err) => {
        if (!cancelled) setVersionsError(err instanceof Error ? err.message : String(err));
      });
    return () => { cancelled = true; };
  }, [open]);

  useEffect(() => {
    if (!open) return;
    const body = dialogBodyRef.current;
    if (!body) return;
    const scrollFocusedInputIntoView = (target: HTMLElement) => {
      const bodyRect = body.getBoundingClientRect();
      const targetRect = target.getBoundingClientRect();
      const bodyCenter = bodyRect.top + bodyRect.height * 0.45;
      const targetCenter = targetRect.top + targetRect.height / 2;
      body.scrollTo({
        top: Math.max(0, body.scrollTop + targetCenter - bodyCenter),
        behavior: "smooth",
      });
    };
    const handleFocusIn = (event: FocusEvent) => {
      const target = event.target;
      if (!(target instanceof HTMLElement)) return;
      if (!target.matches("input, textarea")) return;
      for (const delay of [80, 260, 520]) {
        window.setTimeout(() => scrollFocusedInputIntoView(target), delay);
      }
    };
    body.addEventListener("focusin", handleFocusIn);
    return () => body.removeEventListener("focusin", handleFocusIn);
  }, [open]);

  const startCreate = () => {
    setSelected(null);
    setForm(withWorkflowFields(emptyForm(defaultAgent)));
    setError("");
    setView("create");
  };

  const startEdit = (task: ScheduledAgentTask) => {
    setSelected(task);
    setForm(taskToWorkflowForm(task));
    setError("");
    setView("edit");
  };

  const workflowOptions = useMemo(() => {
    const ids = new Set(publishedVersions.map((item) => item.workflow_id));
    if (form.workflow_id) ids.add(form.workflow_id);
    return [...ids].sort();
  }, [publishedVersions, form.workflow_id]);

  const versionOptions = useMemo(() => {
    const ids = publishedVersions
      .filter((item) => item.workflow_id === form.workflow_id)
      .map((item) => item.version);
    // Keep a pinned version visible when editing, even if it is no longer published.
    if (form.workflow_version_id && !ids.includes(form.workflow_version_id)) {
      ids.push(form.workflow_version_id);
    }
    return ids.sort();
  }, [publishedVersions, form.workflow_id, form.workflow_version_id]);

  const versionUnpublished = Boolean(
    form.workflow_version_id &&
    !publishedVersions.some((item) => item.workflow_id === form.workflow_id && item.version === form.workflow_version_id),
  );

  const save = async () => {
    if (!rootId || saving) return;
    if (!form.name.trim()) {
      setError(t("scheduled.nameRequired"));
      return;
    }
    if (!hasRunnableWorkflow(form)) {
      setError(t("scheduled.workflowRequired"));
      return;
    }
    setSaving(true);
    setError("");
    try {
      const payload = {
        root_id: rootId,
        name: form.name.trim(),
        enabled: form.enabled,
        task_cron: form.task_cron,
        agent: form.agent,
        model: form.model,
        mode: form.mode,
        effort: form.effort,
        fast_service: form.fast_service,
        workflow_id: form.workflow_id.trim(),
        workflow_version_id: form.workflow_version_id.trim(),
        prompt: form.prompt,
        new_session_cron: form.new_session_cron,
      };
      if (view === "edit" && selected) {
        await updateScheduledAgentTask(selected.id, payload);
      } else {
        await createScheduledAgentTask(payload);
      }
      await loadTasks();
      setView("list");
      setSelected(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setSaving(false);
    }
  };

  const remove = async (task: ScheduledAgentTask) => {
    if (!rootId) return;
    if (!await confirmDialog({ message: t("scheduled.confirmDelete", { name: task.name || task.id }), danger: true })) {
      return;
    }
    setError("");
    try {
      await deleteScheduledAgentTask(rootId, task.id);
      await loadTasks();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  };

  const runNow = async (task: ScheduledAgentTask) => {
    if (!rootId || runningTaskId) return;
    if (!hasRunnableWorkflow(task)) {
      setError(t("scheduled.legacyCannotRun"));
      return;
    }
    setRunningTaskId(task.id);
    setError("");
    try {
      await runScheduledAgentTask(rootId, task.id);
      await loadTasks();
    } catch (err) {
      // Dispatch failures are persisted as last_error on the task; reload so
      // the list shows that persisted state instead of a stale row.
      await loadTasks();
      setError(t("scheduled.runFailed", { error: err instanceof Error ? err.message : String(err) }));
    } finally {
      setRunningTaskId(null);
    }
  };

  const toggleEnabled = async (task: ScheduledAgentTask) => {
    if (!rootId) return;
    if (!task.enabled && !hasRunnableWorkflow(task)) {
      setError(t("scheduled.legacyCannotEnable"));
      return;
    }
    setError("");
    try {
      await updateScheduledAgentTask(task.id, {
        root_id: rootId,
        name: task.name,
        enabled: !task.enabled,
        task_cron: task.task_cron,
        agent: task.agent,
        model: task.model || "",
        mode: task.mode || "",
        effort: task.effort || "",
        fast_service: task.fast_service || "",
        workflow_id: task.workflow_id,
        workflow_version_id: task.workflow_version_id || "",
        prompt: task.prompt,
        new_session_cron: task.new_session_cron || "",
      });
      await loadTasks();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  };

  return {
    view,
    setView,
    tasks,
    selected,
    form,
    setForm,
    loading,
    saving,
    error,
    versionsError,
    versionUnpublished,
    workflowOptions,
    versionOptions,
    runningTaskId,
    dialogBodyRef,
    startCreate,
    startEdit,
    save,
    remove,
    runNow,
    toggleEnabled,
  };
}
