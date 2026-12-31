export { confirmDialog as confirmSessionChange } from "../../services/dialog";
export { fetchSessionTail, fetchRunPreviews, updateNodeSettings } from "../../services/task/runView";
import { useEffect, useRef, useState } from "react";
import { applyWorkflowNodeSessionOperation, fetchTaskEngine, fetchWorkflowNodeRuns } from "../../services/task/runView";
import type { WorkflowNodeSessionOperation, WorkflowRunNodeRuns } from "../../shared/taskComments";

// 运行视图入口的取数逻辑（.ts，允许 import services —— 视图 .tsx 不允许）。
//
// 只有任务被显式迁移到 WorkflowRun 引擎后 runId 才非空；legacy 任务一律为空，
// 入口不渲染。所有请求显式传 nodeId（跨节点铁律：不传会静默打激活节点）。
//
// 这里只取数：审批与提问统一走任务详情的 pending_asks（useTaskPendingAsks），
// 运行视图不再持有任何决定入口。
export async function applyRunViewNodeSessionOperation(
  rootId: string,
  taskId: string,
  sourceNodeId: string | undefined,
  nodeID: string,
  operation: WorkflowNodeSessionOperation,
  sessionKey?: string,
  reason?: string,
  runId?: string,
): Promise<void> {
  await applyWorkflowNodeSessionOperation(rootId, taskId, nodeID, sourceNodeId, operation, sessionKey, reason, runId);
}

export type RunViewState = {
  runId: string;
  /** 引擎探测是否已有结论：false 时入口不该抢先渲染「直连节点」。 */
  engineReady: boolean;
  engine: string;
  /** 按轮次分组的运行历史（旧的在前）；未取到为 null，空数组是「取到了但一条都没有」。 */
  runs: WorkflowRunNodeRuns[] | null;
  loading: boolean;
  /** Identity of the history snapshot, including the task refresh key. */
  runsKey: string;
  error: string;
};

export function useRunViewEntry(
  rootId: string,
  taskId: string,
  nodeId?: string,
  refreshKey?: string,
  /** 由同一行的胶囊组控制：折叠时不取节点行，但保留已取到的状态。 */
  open = false,
): RunViewState {
  const [runId, setRunId] = useState("");
  const [engineReady, setEngineReady] = useState(false);
  const [engineKey, setEngineKey] = useState("");
  const expectedEngineKey = JSON.stringify([rootId, taskId, nodeId, refreshKey]);
  const [engine, setEngine] = useState("");
  const [runs, setRuns] = useState<WorkflowRunNodeRuns[] | null>(null);
  const [loading, setLoading] = useState(false);
  const [runsKey, setRunsKey] = useState("");
  const [error, setError] = useState("");
  const identityRef = useRef("");
  const loadedRunIdRef = useRef("");

  // 任务身份变化（切换卡片/节点）时整体重置；refreshKey 变化只重新探测引擎。
  // 引擎绑定在对话回合开始时才从 legacy 变成 workflow，只在挂载时探测一次会让
  // 新建任务当场跑完 workflow 也看不到运行视图。
  useEffect(() => {
    const identity = `${rootId}|${taskId}|${nodeId || ""}`;
    if (identityRef.current !== identity) {
      identityRef.current = identity;
      setRunId("");
      setEngineReady(false);
      setEngine("");
      setRuns(null);
      setLoading(false);
      setError("");
      loadedRunIdRef.current = "";
    }
    let cancelled = false;
    fetchTaskEngine(rootId, taskId, nodeId)
      .then((engine) => {
        if (cancelled) return;
        const next = engine?.engine === "workflow" ? engine.runflow_id || "" : "";
        setRunId(next);
        setEngine(engine.engine);
        setError("");
        setEngineKey(expectedEngineKey);
        setEngineReady(true);
      })
      .catch(() => {
        if (!cancelled) { setRunId(""); setEngine("unavailable"); setEngineKey(expectedEngineKey); setEngineReady(true); }
      });
    return () => {
      cancelled = true;
    };
  }, [rootId, taskId, nodeId, refreshKey]);

  // 引擎换绑到新 Run 时旧轮次立即作废：新回合建的 Run 与旧 Run 的节点行是两套
  // 数据，混在一份 runs 里会让「第 N 轮」错位。
  useEffect(() => {
    if (loadedRunIdRef.current === runId) return;
    loadedRunIdRef.current = runId;
    setRuns(null);
    setError("");
  }, [runId]);

  // 展开时才取数（折叠状态不发请求）。refreshKey 也重取：新回合开始的 Run 与
  // 节点行都是回合中途才出现的，不跟着重取就永远停在展开那一刻的快照。
  //
  useEffect(() => {
    if (!open || !runId || engineKey !== expectedEngineKey) {
      setRunsKey("");
      setLoading(false);
      return undefined;
    }
    let cancelled = false;
    setLoading(true);
    fetchWorkflowNodeRuns(rootId, taskId, nodeId)
      .then(async (result) => {
        if (cancelled) return;
        setRuns(result.runs);
        setRunsKey(JSON.stringify([rootId, taskId, nodeId, refreshKey, runId]));
        setError("");
      })
      .catch((err) => {
        if (!cancelled) setError(err instanceof Error ? err.message : String(err));
      })
      .finally(() => {
        if (!cancelled) setLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [open, runId, rootId, taskId, nodeId, refreshKey, engineKey, expectedEngineKey]);

  return {
    runId,
    engineReady: engineReady && engineKey === expectedEngineKey,
    engine,
    runs,
    runsKey,
    loading,
    error,
  };
}
