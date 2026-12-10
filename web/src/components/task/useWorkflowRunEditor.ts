// 运行中 workflow 的 run 模式编辑状态：拉取 run 快照 + 本轮触发标记，
// 暴露本地可编辑图、冻结集合、CAS 保存与冲突恢复。
//
// 为什么不用 useWorkflowDraftEditor：那是草稿生命周期（list/create/drafts API）。
// run 模式只认 `PUT /api/tasks/{id}/workflow-run` 的整数 revision CAS，
// 冲突时保留本地编辑、重拉 revision/run，让用户能带着新 revision 重试。
import { useCallback, useEffect, useMemo, useState } from "react";
import {
  fetchWorkflowNodeRuns,
  fetchWorkflowRun,
  putWorkflowRunGraph,
  WorkflowRunEditConflictError,
} from "../../services/task/runView";
import type { WorkflowGraph } from "../../shared/workflowModel";
import type { WorkflowRunNodeRuns, WorkflowRunPayload } from "../../shared/taskComments";
import { workflowRunFrozenNodeIDs, type WorkflowRunTriggerMarker } from "./workflowAuthoring/runFrozen";

/** 打开 run 模式编辑器所需的坐标：哪个 root、哪个任务、哪台节点。 */
export type WorkflowRunEditorTarget = {
  rootId: string;
  taskId: string;
  nodeId?: string;
};

export type WorkflowRunEditorConflict = {
  currentRevision?: number;
  message?: string;
};

/**
 * 保存编排（依赖注入，纯函数）：CAS 成功 → 用服务端图覆盖本地并清冲突；
 * 409 → 保留本地编辑，只把 revision/run 刷到服务端最新并报冲突，允许重试；
 * 其他错误 → 上报，本地与 revision 都不动。抽出来是为了能在 node 环境行为测试。
 */
export async function saveRunGraph(deps: {
  putGraph: () => Promise<void>;
  refreshRun: () => Promise<WorkflowRunPayload | null>;
  onSaved: (payload: WorkflowRunPayload) => void;
  onConflict: (conflict: WorkflowRunEditorConflict) => void;
  onError: (message: string) => void;
}): Promise<boolean> {
  try {
    await deps.putGraph();
    const payload = await deps.refreshRun();
    if (payload) deps.onSaved(payload);
    return true;
  } catch (e) {
    if (e instanceof WorkflowRunEditConflictError) {
      deps.onConflict({ currentRevision: e.currentRevision, message: e.message });
      // 冲突恢复：本地编辑保留，revision/run 重拉到最新，用户可直接重试保存。
      await deps.refreshRun();
      return false;
    }
    deps.onError(e instanceof Error ? e.message : String(e));
    return false;
  }
}

export type WorkflowRunEditor = {
  run: WorkflowRunPayload | null;
  graph: WorkflowGraph | null;
  setGraph: (graph: WorkflowGraph) => void;
  revision: number;
  frozenNodeIDs: Set<string>;
  loading: boolean;
  saving: boolean;
  error: string;
  conflict: WorkflowRunEditorConflict | null;
  /** 重新拉取 run 快照并用服务端图覆盖本地编辑（也用于「还原」）。 */
  reload: () => Promise<void>;
  /** CAS 保存；返回是否成功。冲突时保留本地编辑并刷新 revision/run。 */
  save: () => Promise<boolean>;
  dismissConflict: () => void;
};

// /workflow-run/nodes 按 Run 分组返回；触发标记取当前 Run 自己的 NodeRun 行。
// 防御：旧形状若把 node_id/loop_path 平铺在 runs 条目上，也照单全收。
type RunMarkerEntry = WorkflowRunNodeRuns & { node_id?: string; loop_path?: string };

function triggerMarkers(
  runs: ReadonlyArray<RunMarkerEntry> | null | undefined,
  runId: string | undefined,
): WorkflowRunTriggerMarker[] {
  const markers: WorkflowRunTriggerMarker[] = [];
  for (const entry of runs ?? []) {
    if (!entry) continue;
    if (runId && entry.id !== runId) continue;
    if (entry.node_id || entry.loop_path) {
      markers.push({ node_id: entry.node_id, loop_path: entry.loop_path });
    }
    for (const nodeRun of entry.node_runs ?? []) {
      markers.push({ node_id: nodeRun.node_id, loop_path: nodeRun.loop_path });
    }
  }
  return markers;
}

export function useWorkflowRunEditor(target: WorkflowRunEditorTarget): WorkflowRunEditor {
  const { rootId, taskId, nodeId } = target;
  const [run, setRun] = useState<WorkflowRunPayload | null>(null);
  const [graph, setGraph] = useState<WorkflowGraph | null>(null);
  const [markers, setMarkers] = useState<WorkflowRunTriggerMarker[]>([]);
  const [revision, setRevision] = useState(0);
  const [loading, setLoading] = useState(false);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");
  const [conflict, setConflict] = useState<WorkflowRunEditorConflict | null>(null);

  // 只刷新 run/revision/触发标记，不动本地 graph——冲突恢复要靠它。
  const refreshRun = useCallback(async (): Promise<WorkflowRunPayload | null> => {
    setLoading(true);
    try {
      const [payload, nodes] = await Promise.all([
        fetchWorkflowRun(rootId, taskId, nodeId),
        fetchWorkflowNodeRuns(rootId, taskId, nodeId),
      ]);
      setRun(payload);
      setRevision(payload.revision);
      setMarkers(triggerMarkers(nodes.runs as ReadonlyArray<RunMarkerEntry> | null, payload.id));
      setError("");
      return payload;
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
      return null;
    } finally {
      setLoading(false);
    }
  }, [rootId, taskId, nodeId]);

  const reload = useCallback(async () => {
    const payload = await refreshRun();
    if (payload) {
      setGraph(payload.graph ?? { nodes: [], edges: [] });
      setConflict(null);
    }
  }, [refreshRun]);

  useEffect(() => {
    void reload();
  }, [reload]);

  const save = useCallback(async (): Promise<boolean> => {
    if (!graph || saving) return false;
    setSaving(true);
    try {
      return await saveRunGraph({
        putGraph: () => putWorkflowRunGraph(rootId, taskId, revision, graph, nodeId),
        refreshRun,
        onSaved: (payload) => {
          setGraph(payload.graph ?? { nodes: [], edges: [] });
          setConflict(null);
        },
        onConflict: setConflict,
        onError: setError,
      });
    } finally {
      setSaving(false);
    }
  }, [graph, saving, rootId, taskId, revision, nodeId, refreshRun]);

  const dismissConflict = useCallback(() => setConflict(null), []);

  const frozenNodeIDs = useMemo(
    () => (run ? workflowRunFrozenNodeIDs(run, markers) : new Set<string>()),
    [run, markers],
  );

  return {
    run,
    graph,
    setGraph,
    revision,
    frozenNodeIDs,
    loading,
    saving,
    error,
    conflict,
    reload,
    save,
    dismissConflict,
  };
}