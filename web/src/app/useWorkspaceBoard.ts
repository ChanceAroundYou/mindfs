/**
 * 跨项目工作台的数据层：跨节点扇出拉任务总览，再按项目聚合成组。
 *
 * 为什么是前端扇出：后端 Overview() 遍历的是**本节点**的 Roots.ListRoots()，
 * 它根本不知道自己被哪个节点调用 —— 请求打到哪台机器，返回的就是那台的项目。
 * 所以「把 nodeId 塞进 TaskOverviewItem」后端做不了，也不必做：前端对每个节点各发一次，
 * 自己打标。扇出的形状照搬 loadMultiProjectSessionGroups（App.tsx 内）：
 * 同一套节点清单、同一套去重键、同一套初始化竞态回退、同样「一节点失败不阻塞其余」。
 *
 * 聚合以 managedRootIds **∪ 任务里出现的 nodeId::root_id** 为基准：
 * 纯 managedRootIds 的话非本机项目即使有任务也不成组（pc 断联恢复后「pc 的任务全没了」，
 * 实测就是这里）；纯 items 的话「一个任务都没有的项目」和「本节点没有、但别的节点有同名项目」
 * 混为一谈 —— 复合键只有对 managedRootIds 逐个求值才认得出来。两者取并集后，
 * 只保留工作台实际展示的待处理和执行中任务，其他项目由项目选择器补齐。
 */

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { OverviewBatch } from "./overviewBatch";
import { currentUser } from "../services/net/authGate";
import { getNodes } from "../services/net/nodeRegistry";
import { useNodeRetry } from "../hooks/useNodeRetry";
import { scopeKey } from "../shared/scope";
import { fetchTasksOverview, type KanbanTask, type TaskOverviewItem } from "../services/tasks";
import type { WorkspaceBoard, WorkspaceProjectGroup, WorkspaceTaskItem } from "../shared/workspaceBoardTypes";
import { isTaskRequiringAttention } from "./appTask";
export type { WorkspaceBoard, WorkspaceProjectGroup, WorkspaceTaskItem } from "../shared/workspaceBoardTypes";

const EMPTY_ITEMS: WorkspaceTaskItem[] = [];

const byUpdatedDesc = (a: WorkspaceTaskItem, b: WorkspaceTaskItem): number =>
  String(b.task.updated_at || "").localeCompare(String(a.task.updated_at || ""));

/**
 * 复合键只用 scopeKey(nodeId, rootId) 不够：本地项目的 rootId 与远端同名项目完全一样，
 * scopeKey 也认不出来（后端 Overview 不带 nodeId，前端打标用的就是空串）。所以本地那一路
 * 要用 managedRootIds 里记下的 nodeId 去对齐。
 */
function scopeKeyForItem(item: WorkspaceTaskItem, getNodeId: (rootId: string) => string | undefined): string {
  const rootId = String(item?.root_id || "");
  const nodeId = String(item?.nodeId || "").trim() || String(getNodeId(rootId) || "").trim();
  return scopeKey(nodeId, rootId);
}

/**
 * 逐个 managedRootIds 求值不出来的，交给这个函数兜底。
 *
 * 以前分组来源只有 managedRootIds（本机 registry 的项目 id）当**基准**，于是非本机项目
 * 即便有任务也不成组——「pc 上跑的任务在 pc 断联恢复后消失」就是这么来的。现在改成
 * 两者取并集：managedRootIds 负责本机项目（含一个任务都没有的，配合筛选后不渲染），
 * 任务里出现的 nodeId::root_id 负责补齐本机清单里没有的（通常是别的节点上的项目）。
 */
function toGroupEntries(
  rootIds: string[],
  getNodeId: (rootId: string) => string | undefined,
  byProject: Map<string, WorkspaceTaskItem[]>,
): Array<{ rootId: string; nodeId: string }> {
  const seen = new Set<string>();
  const entries: Array<{ rootId: string; nodeId: string }> = [];
  const push = (rootId: string, nodeId: string) => {
    const key = scopeKey(nodeId, rootId);
    if (!rootId || seen.has(key)) return;
    seen.add(key);
    entries.push({ rootId, nodeId });
  };
  for (const rootId of rootIds) {
    if (!rootId) continue;
    // 当前选中的项目优先按其选中节点路由，避免同名项目被多节点表覆盖到错误节点
    const nodeId = String(getNodeId(rootId) || "").trim();
    if (nodeId) push(rootId, nodeId);
  }
  // 任务里出现、但本机项目清单里没有的组合（比如别的节点上的项目）
  for (const [key, bucket] of byProject) {
    if (seen.has(key) || bucket.length === 0) continue;
    const first = bucket[0];
    push(String(first?.root_id || ""), String(first?.nodeId || "").trim());
  }
  return entries;
}

/** 与工作台两个分区同口径。运行中同时待答的任务只计一次。 */
export function isWorkspaceTaskVisible(task: KanbanTask): boolean {
  return !task.archived_at && (task.status === "running" || isTaskRequiringAttention(task));
}

export function useWorkspaceBoard(params: {
  /** 只有切到 workspace 才拉数 */
  enabled: boolean;
  /** 整包重拉的版本号：WS 每次 task.updated 自增（首屏 + 兜底），避免高频事件把扇出打爆 */
  refreshToken: number;
  /** 聚合基准：没有任务的项目也必须在工作台上出现 */
  managedRootIds: string[];
  getRootDisplayName: (rootId: string | null | undefined, nodeId?: string | null) => string;
  getNodeColor: (rootId: string, nodeId?: string | null) => string | null;
  /**
   * 组名（含同名项目的节点后缀）。分组必须按**分组自己那台机器**取名 ——
   * fn 与 pc 都有 `docs`，只按 rootId 查表拿到的是首个节点那份的名字/颜色。
   */
  getProjectLabel?: (rootId: string, nodeId?: string | null) => string;
  getNodeId: (rootId: string) => string | undefined;
  /** getNodes() 未就绪时的回退节点，与会话侧 loadMultiProjectSessionGroups 同一口径 */
  fallbackNodeId: string;
  /**
   * 取本机已知的该任务最新版本（taskDetailsById 的读取函数）。
   *
   * 为什么工作台要回头读这张表：扇出拉回的那份 items 是**发完就冻结**的快照，
   * 而卡片上所有动作（完成/立即执行/暂停/删除）与 WS 的 task.updated 都只更新
   * taskDetailsById —— 不接这个读取器，点了按钮卡片就纹丝不动。
   * 纯远端任务本机没有这张表，回退扇出原值，行为不变。
   */
  getLiveTask: (taskId: string) => KanbanTask | undefined;
  isTaskUnread?: (item: WorkspaceTaskItem) => boolean;
}): WorkspaceBoard {
  const {
    enabled, refreshToken, managedRootIds, getRootDisplayName,
    getNodeColor, getProjectLabel, getNodeId, fallbackNodeId, getLiveTask, isTaskUnread,
  } = params;
  const [items, setItems] = useState<WorkspaceTaskItem[]>(EMPTY_ITEMS);
  const [loading, setLoading] = useState(false);
  const [localToken, setLocalToken] = useState(0);
  const [retryToken, setRetryToken] = useState(0);
  const snapshots = useRef(new Map<string, WorkspaceTaskItem[]>());
  const failures = useRef(new Set<string>());
  const previous = useRef<{ account: string; refreshKey: string; retries: number } | undefined>(undefined);
  const snapshotAccount = useRef("");
  // 本轮拉取失败的节点（B3）：远端断联时它们的任务会缺席，必须显式提示，
  // 否则「任务凭空消失」和「那边真的没任务」长得一模一样。
  const [unreachableNodes, setUnreachableNodes] = useState<Array<{ id: string; name: string }>>([]);
  // 这些每渲染都会新造一份，塞进依赖会把 effect 抖成死循环 —— 用 ref 读最新值
  const cfgRef = useRef(params);
  cfgRef.current = params;
  // 有节点拉失败时按退避节奏自动重跑扇出；成功即停，标记随之消失。
  const nodeRetry = useNodeRetry();

  // enabled 从 false 翻到 true 的那一次渲染，本地节点可能还没进 getNodes()/managedRootIds。
  // 若 effect 只认依赖值、而那些值此时恰好没变化，切到工作台就会看到一台节点都不扇出。
  const user = currentUser();
  const account = JSON.stringify([user?.id, user?.username]);
  const initialRoots = useRef(managedRootIds);
  const batch = useRef(new OverviewBatch<TaskOverviewItem[]>());
  const fanoutKey = enabled
    ? `${managedRootIds.join(",")}|${getNodes().map((n) => String((n as any)?.id || "")).join(",")}`
    : "";
  useEffect(() => {
    if (!enabled) {
      batch.current.clear();
      nodeRetry.reset();
      previous.current = undefined;
      return;
    }
    const refreshKey = JSON.stringify([refreshToken, localToken, fanoutKey]);
    const prior = previous.current;
    const retryOnly = prior?.account === account && prior.refreshKey === refreshKey && prior.retries !== retryToken;
    previous.current = { account, refreshKey, retries: retryToken };
    const request = batch.current.begin(JSON.stringify([account, refreshToken, localToken, retryToken]));
    let cancelled = false;
    nodeRetry.clear();
    setLoading(true);
    void (async () => {
      const cfg = cfgRef.current;
      // 1) 节点全集 = getNodes() ∪ managedRootIds 解析出的节点。
      //    两个来源都要：getNodes() 在初始化竞态下可能还是空，反过来本地当前节点
      //    也可能还没进 getNodes()，取并集才不漏（与 App.tsx 会话侧同一口径）。
      const fromNodes = getNodes()
        .map((n) => String((n as any)?.id || "").trim())
        .filter(Boolean);
      const fromRoots = cfg.managedRootIds
        .map((rid) => String(cfg.getNodeId(rid) || "").trim())
        .filter(Boolean);
      const nodeIds = Array.from(new Set([...fromNodes, ...fromRoots]));
      const targets = nodeIds.length > 0
        ? nodeIds
        : [String(cfg.fallbackNodeId || "").trim()].filter(Boolean);
      const active = new Set(targets);
      if (snapshotAccount.current !== account) {
        snapshotAccount.current = account;
        snapshots.current.clear();
        failures.current.clear();
      }
      for (const id of snapshots.current.keys()) {
        if (!active.has(id)) snapshots.current.delete(id);
      }
      for (const id of failures.current) {
        if (!active.has(id)) failures.current.delete(id);
      }
      const pending = retryOnly ? targets.filter(id => failures.current.has(id)) : targets;
      const publish = () => {
        if (cancelled) return;
        const byKey = new Map<string, WorkspaceTaskItem>();
        for (const rows of snapshots.current.values()) {
          for (const item of rows) {
            if (!item?.task?.id || !item.root_id) continue;
            const key = `${item.nodeId}::${item.root_id}::${item.task.id}`;
            const previous = byKey.get(key);
            if (!previous || String(item.task.updated_at || "") > String(previous.task.updated_at || "")) byKey.set(key, item);
          }
        }
        setItems(Array.from(byKey.values()));
        setUnreachableNodes(Array.from(failures.current, id => ({
          id,
          name: getNodes().find(node => node.id === id)?.name || id,
        })));
      };
      publish();
      await Promise.all(pending.map(async (nid) => {
        try {
          const list = await request(nid, () => fetchTasksOverview(nid || undefined));
          if (cancelled) return;
          snapshots.current.set(nid, list.map(item => ({
            ...item,
            nodeId: nid,
            task: { ...item.task, _nodeId: item.task._nodeId || nid },
          })));
          failures.current.delete(nid);
          setLoading(false);
        } catch {
          if (cancelled) return;
          failures.current.add(nid);
        }
        publish();
      }));
      if (cancelled) return;
      batch.current.finish(!cfg.managedRootIds.length && cfg.managedRootIds === initialRoots.current);
      if (failures.current.size) {
        nodeRetry.schedule(() => setRetryToken(n => n + 1));
      } else {
        nodeRetry.reset();
      }
      setLoading(false);
    })();
    return () => { cancelled = true; };
  }, [enabled, refreshToken, localToken, retryToken, fanoutKey, account]);

  const refresh = useCallback(() => setLocalToken((n) => n + 1), []);

  /**
   * 卡片挂哪个 task 版本：taskDetailsById 优先，但要按 updated_at 单调，
   * 否则一张迟到的扇出快照会把刚点完的状态又盖回去（与 applyTaskDetails
   * 里的 shouldApplyTaskDetail 同一口径 —— 那个护栏管写，这里管读）。
   *
   * 相等时也用 live：提问卡收口这类变化只是派生字段（pending_approval /
   * router_ask）变了，tasks.updated_at 不会动。若这里写成严格大于，task.updated
   * 送来的新投影会被同版本的扇出快照挡掉，卡上的问号/等待提示永远不消失。
   * 没有更版本时原样返回扇出那份：纯远端任务永远走这条。
   */
  const liveVersion = useCallback(
    (item: WorkspaceTaskItem): WorkspaceTaskItem => {
      const live = getLiveTask(String(item?.task?.id || ""));
      if (!live) return item;
      if (!(String(live.updated_at || "") >= String(item.task.updated_at || ""))) return item;
      // 换上的这份来自 taskDetailsById，未必带 _nodeId（详情面板灌进来的就没打标）。
      // 卡片动作按它选节点，丢了就等于退回「按 rootId 反查」那条错派路径。
      const nodeId = String((live as any)?._nodeId || "").trim()
        || String((item.task as any)?._nodeId || "").trim()
        || String(item.nodeId || "").trim();
      return { ...item, task: nodeId ? { ...live, _nodeId: nodeId } : live };
    },
    [getLiveTask],
  );

  const projects = useMemo<WorkspaceProjectGroup[]>(() => {
    const byProject = new Map<string, WorkspaceTaskItem[]>();
    for (const raw of items) {
      const item = liveVersion(raw);
      const key = scopeKeyForItem(item, getNodeId);
      const bucket = byProject.get(key);
      if (bucket) bucket.push(item);
      else byProject.set(key, [item]);
    }
    return toGroupEntries(managedRootIds, getNodeId, byProject)
      .map(({ rootId, nodeId }) => {
        const key = scopeKey(nodeId, rootId);
        const bucket = (byProject.get(key) || []).slice().sort(byUpdatedDesc);
        return {
          key,
          rootId,
          // 名字与颜色都取**分组自己那台机器**的那份；同名项目再补节点后缀
          rootName: (getProjectLabel ? getProjectLabel(rootId, nodeId) : getRootDisplayName(rootId, nodeId)) || rootId,
          nodeId,
          color: getNodeColor(rootId, nodeId) || null,
          tasks: bucket.filter((item) => isWorkspaceTaskVisible(item.task) || !!isTaskUnread?.(item)),
        };
      })
      .filter((group) => group.tasks.length > 0);
  }, [items, managedRootIds, getNodeId, getRootDisplayName, getProjectLabel, getNodeColor, liveVersion, isTaskUnread]);

  return snapshotAccount.current === account
    ? { projects, loading, unreachableNodes, refresh }
    : { projects: [], loading: enabled, unreachableNodes: [], refresh };
}
