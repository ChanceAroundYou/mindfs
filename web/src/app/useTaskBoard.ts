/**
 * 看板/任务编排核心 —— T1 簇（5 个 useCallback + 3 个 useEffect + useRefreshSpin，~308 行）。
 *
 * 覆盖：任务详情缓存合并与淘汰、看板加载（Abort/seq 防旧请求覆盖）、
 * 任务移动/删除/worktree rebuild/finish、工作台结构刷新。
 *
 * 做法：hook，参数面 UseTaskBoardParams 即完整契约；函数体逐字搬入
 * （保持源码正则断言可命中，配合 source-map 注册）。
 *
 * TDZ：handleMoveKanbanTask 引用 refreshTaskWorktree（来自 useProjectTreeWorktrees，
 * 在 App.tsx 中后置初始化）。通过 refreshTaskWorktreeRef 传入，调用点用可选链，
 * 保持原 lazy 语义（回调在渲染后执行，ref 已赋值）。
 */
import { useCallback, useEffect, useRef, type MutableRefObject, type Dispatch, type SetStateAction } from "react";
import { useI18n } from "../i18n";
import { getRootNodeId } from "../services/net/rootNode";
import { shouldApplyTaskDetail } from "../services/taskDetailOrder";
import { carryTaskNodeTag } from "../shared/taskNodeTag";
import { taskActionNodeId } from "../services/task/routing";
import { mergeCompleteTaskDetail } from "../services/task/indexProjection";
import { taskScopeNeedsLoad, useTaskBoardIndex } from "./useTaskBoardIndex";
import {
  archiveTask,
  beginTaskFinishWorktree,
  deleteTask,
  fetchTaskDetails,
  getCachedTaskDetails,
  getCachedTaskMeta,
  isTaskGoneError,
  moveTask,
  pruneCachedTaskDetails,
  rebuildTaskWorktree,
  taskSyncFilters,
  upsertCachedTaskDetails,
  FinishWorktreeConflict,
  FinishWorktreeDirty,
  FinishWorktreeUserChanges,
  type KanbanTask,
  type TaskDetail,
} from "../services/tasks";
import { protectedAPIReady } from "../services/net/api";
import { reportError } from "../services/net/error";
import { confirmDialog } from "../services/dialog";
import { reportTaskNotice } from "./taskNotice";
import { firstTaskInputFromDetail, taskSessionKeysFromDetail } from "./appTask";
import { type ManagedRootPayload } from "./appMisc";
import type { MoveKanbanAction } from "../components/task/taskBoardTypes";
import { useRefreshSpin } from "../hooks";
import { useTaskDetailsPrune } from "./useTaskDetailsPrune";

export interface UseTaskBoardParams {
  mainView: string;
  currentRootId: string | null;
  currentRootNodeId: string | null;
  currentRootIdRef: MutableRefObject<string | null>;
  currentRootNodeIdRef: MutableRefObject<string | null>;
  managedRootByIdRef: MutableRefObject<Record<string, ManagedRootPayload>>;
  taskDetailsById: Record<string, TaskDetail>;
  taskDetailsByIdRef: MutableRefObject<Record<string, TaskDetail>>;
  kanbanTasks: KanbanTask[];
  selectedKanbanTaskId: string;
  kanbanLoadSeqRef: MutableRefObject<number>;
  kanbanAbortRef: MutableRefObject<AbortController | null>;
  workspaceBoardRefreshRef: MutableRefObject<(() => void) | null>;
  workspaceOpenRef: MutableRefObject<boolean>;
  refreshTaskWorktreeRef: MutableRefObject<((rootId: string, worktreePath: string) => Promise<void>) | null>;
  setTaskDetailsById: Dispatch<SetStateAction<Record<string, TaskDetail>>>;
  setTaskFirstInputById: Dispatch<SetStateAction<Record<string, string>>>;
  setTaskSessionKeysById: Dispatch<SetStateAction<Record<string, string[]>>>;
  setKanbanTaskCountItems: Dispatch<SetStateAction<KanbanTask[]>>;
  setKanbanTasks: Dispatch<SetStateAction<KanbanTask[]>>;
  setKanbanTasksLoading: Dispatch<SetStateAction<boolean>>;
  setSelectedKanbanTaskId: Dispatch<SetStateAction<string>>;
  getNodeIdForRoot: (rootId: string) => string | undefined;
  t: ReturnType<typeof useI18n>["t"];
}

export function useTaskBoard(params: UseTaskBoardParams) {
  const {
    mainView,
    currentRootId,
    currentRootNodeId,
    currentRootIdRef,
    currentRootNodeIdRef,
    managedRootByIdRef,
    taskDetailsById,
    taskDetailsByIdRef,
    kanbanTasks,
    selectedKanbanTaskId,
    kanbanLoadSeqRef,
    kanbanAbortRef,
    workspaceBoardRefreshRef,
    workspaceOpenRef,
    refreshTaskWorktreeRef,
    setTaskDetailsById,
    setTaskFirstInputById,
    setTaskSessionKeysById,
    setKanbanTaskCountItems,
    setKanbanTasks,
    setKanbanTasksLoading,
    setSelectedKanbanTaskId,
    getNodeIdForRoot,
    t,
  } = params;

  const pruneTaskDetails = useTaskDetailsPrune({
    taskDetailsByIdRef, setTaskDetailsById, setTaskFirstInputById,
    setTaskSessionKeysById, setKanbanTasks, setKanbanTaskCountItems,
  });

  const applyTaskDetails = useCallback((rootId: string, details: TaskDetail[], persist = true) => {
    const curNid = String(currentRootNodeIdRef.current || "").trim();
    const curRoot = String(currentRootIdRef.current || "");
    // 传进来的可能是**裸**详情（面板按 task_number 重拉、WS 局部更新都不带
    // `_nodeId`）。直接覆盖会把工作台按来源节点打好的标抹掉，任务随即失去归属，
    // 后续请求回落到 active node —— 跨节点任务在那边没有 root，回 `root not found`。
    // 这里先把在册的标补回去，后面的节点隔离与缓存前缀才拿得到正确节点。
    details = details.map((detail) =>
      mergeCompleteTaskDetail(
        carryTaskNodeTag(detail, detail?.task?.id ? taskDetailsByIdRef.current[String(detail.task.id)] : undefined),
        detail?.task?.id ? taskDetailsByIdRef.current[String(detail.task.id)] : undefined,
      ),
    );
    // 节点以**数据自带的**为准：工作台详情是跨节点取的，`_nodeId` 是唯一可靠的归属。
    // 只靠 rootId 反查的话，同名项目（fn 与 pc 都有 `docs`）会查到另一台机器，
    // 缓存也跟着写成不带节点前缀的老键 —— 两个项目从此共用一份详情。
    const detailNid = String(details.find((d) => String((d?.task as any)?._nodeId || "").trim())?.task?._nodeId || "").trim();
    // 节点隔离：当前根的旧节点数据不污染视图（旧请求迟到或 WS 跨节点）
    // 不直接依赖 getNodeIdForRoot（前向引用），改用 ref + 回退表
    const sid = detailNid || (rootId === curRoot ? curNid : String((managedRootByIdRef.current as Record<string, any>)[rootId]?._nodeId || getRootNodeId(rootId) || "").trim());
    if (sid && curNid && sid !== curNid && rootId === curRoot) {
      const filteredByNode = details.filter((d) => {
        const did = String((d.task as any)?._nodeId || "").trim();
        return !did || did === sid;
      });
      if (filteredByNode.length === 0) return;
      details = filteredByNode;
    }
    const accepted = details.filter(
      (detail) =>
        detail?.task?.id &&
        shouldApplyTaskDetail(taskDetailsByIdRef.current[detail.task.id], detail),
    );
    if (accepted.length === 0) return;
    // 工作台的卡来自扇出快照，快照**发出即冻结**：之后才出现的任务（别的窗口建的、
    // 断线期间发生的、另一台设备建的）根本不在快照里，getLiveTask 换不到它的内容 ——
    // 不重拉，这张卡在工作台上永远不出现（实测：登录后建的卡在默认视图里一直空着，
    // 只有刷新或切一次视图才看得见）。这里按「本机第一次见到这个 task id」触发一次重拉，
    // 而不是挂在每条 task.updated 上 —— 后者才是 refreshWorkspaceBoard 注释里禁的那件事。
    const unseenTask = accepted.some(
      (detail) => !taskDetailsByIdRef.current[String(detail.task.id)],
    );
    const nextSnapshot = { ...taskDetailsByIdRef.current };
    accepted.forEach((detail) => {
      nextSnapshot[detail.task.id] = detail;
    });
    taskDetailsByIdRef.current = nextSnapshot;
    setTaskDetailsById((prev) => {
      const next = { ...prev };
      accepted.forEach((detail) => {
        if (shouldApplyTaskDetail(next[detail.task.id], detail)) {
          next[detail.task.id] = detail;
        }
      });
      return next;
    });
    setTaskFirstInputById((prev) => {
      const next = { ...prev };
      accepted.forEach((detail) => {
        next[detail.task.id] = firstTaskInputFromDetail(detail);
      });
      return next;
    });
    setTaskSessionKeysById((prev) => {
      const next = { ...prev };
      accepted.forEach((detail) => {
        next[detail.task.id] = taskSessionKeysFromDetail(detail);
      });
      return next;
    });
    setKanbanTaskCountItems((prev) => {
      const byId = new Map(prev.map((task) => [task.id, task]));
      accepted.forEach((detail) => byId.set(detail.task.id, detail.task));
      return Array.from(byId.values()).sort((a, b) => String(b.updated_at || "").localeCompare(String(a.updated_at || "")));
    });
    if (unseenTask && workspaceOpenRef.current) {
      workspaceBoardRefreshRef.current?.();
    }
    if (persist) {
      // 先用数据自带的 `_nodeId`，再退回当前根/回退表：没有节点就等于写老式裸键，
      // 同名项目的另一台会读到同一份缓存。
      const persistNode = detailNid || String(currentRootNodeIdRef.current || "").trim() || String((managedRootByIdRef.current as Record<string, any>)[rootId]?._nodeId || getRootNodeId(rootId) || "").trim() || undefined;
      void upsertCachedTaskDetails(rootId, accepted, persistNode);
    }
  }, []);

  /**
   * 重拉一遍工作台**结构**（有哪些项目、每组几张卡）。
   *
   * 卡片上挂的那个 task 本身已经由 getLiveTask 就地更新了（状态文字/颜色立刻变），
   * 这里补的是 applyTaskDetails 看不见的那半边：任务被删掉、worktree 被清掉、
   * 筛选下某张卡该不该还在。为此重拉的是整包扇出，代价不低，所以只在
   * 「结构真的可能变了」的用户动作与后台收尾上调用 ——
   * **不要**挂到 WS 的 task.updated 上，那会变成每条推送扇出一次。
   * 转发 ref 为 null 表示工作台没打开（refresh 还没挂上来），直接跳过。
   */
  const refreshWorkspaceBoard = useCallback(() => {
    workspaceBoardRefreshRef.current?.();
  }, []);

  /**
   * 本页会话里已经做过「全量对账」的 root（键含节点）。
   *
   * 没有记录的第一次拉取必须走全量：增量响应在结构上就看不见「少了谁」，而
   * 缓存里可能躺着一张服务端早就删掉的卡 —— 删它的是别的设备、或者当时本页
   * 断线没收到 task.deleted。只按增量走，这张幽灵卡每次打开页面都活着，用户
   * 点「完成 / 删除」只会拿到 no rows（实测：llmux #16 10:24 服务端已删，
   * 12:29 浏览器刷新后仍渲染，完成回 400、删除回 404）。
   *
   * 之后同一 root 的重复加载仍走增量（省流量），手动刷新按钮照样强制全量。
   */
  const reconciledRootsRef = useRef<Set<string>>(new Set());
  const displayedScope = useRef<string | null>(null);

  /**
   * 把一张「服务端已经没有」的任务从看板上摘掉（内存 + IndexedDB + 工作台结构）。
   *
   * 与 WS `task.deleted` 走同一条收尾路径，区别只在触发源：那张卡是幽灵 ——
   * 删它的是另一台设备，或者当时本页断线没收到广播，于是它只活在缓存里。
   * 用户点「完成 / 删除」时服务端回 `sql: no rows in result set`，不摘掉的话
   * 这张卡每点一次失败一次，永远粘在板上。
   */
  const dropKanbanTask = useCallback((rootId: string, taskId: string, nodeId?: string) => {
    const keep = Object.keys(taskDetailsByIdRef.current).filter((id) => id !== taskId);
    pruneTaskDetails(rootId, keep, nodeId);
    const nid = String(nodeId || "").trim() || undefined;
    void pruneCachedTaskDetails(rootId, keep, nid);
    refreshWorkspaceBoard();
  }, [pruneTaskDetails, refreshWorkspaceBoard]);

  const loadKanbanTasks = useCallback(async (rootId?: string | null, force = false) => {
    if (!protectedAPIReady()) {
      return;
    }
    const targetRoot = rootId || currentRootIdRef.current;
    if (!targetRoot) {
      displayedScope.current = null;
      setKanbanTasks([]);
      setKanbanTaskCountItems([]);
      setTaskDetailsById({});
      setTaskFirstInputById({});
      setTaskSessionKeysById({});
      return;
    }
    // 不直接依赖 getNodeIdForRoot（前向引用），内联解析避免 TSC 提前引用
    const resolveNodeId = (rid: string): string | undefined => {
      const r = String(rid || "").trim();
      if (!r) return undefined;
      if (r === String(currentRootIdRef.current || "")) {
        const nid = String(currentRootNodeIdRef.current || "").trim();
        if (nid) return nid;
      }
      const entry = (managedRootByIdRef.current as Record<string, any>)[r];
      const enid = String(entry?._nodeId || "").trim();
      if (enid) return enid;
      return String(getRootNodeId(r) || "").trim() || undefined;
    };
    const snapNode = resolveNodeId(targetRoot) || null;
    // 权威集合只能来自全量响应：force 是对账请求，本页第一次拉这个 root 也是。
    const scopeKey = `${snapNode || ""}::${targetRoot}`;
    const authoritative = force || !reconciledRootsRef.current.has(scopeKey);
    const seq = ++kanbanLoadSeqRef.current;
    kanbanAbortRef.current?.abort();
    const controller = new AbortController();
    kanbanAbortRef.current = controller;
    // 同一看板后台对账期间保留已展示的卡片和展开状态，不用旧缓存覆盖最新推送。
    const keepVisible = displayedScope.current === scopeKey;
    if (!keepVisible) setKanbanTasksLoading(true);
    try {
      const cached = keepVisible ? [] : await getCachedTaskDetails(targetRoot, snapNode || undefined);
      if (cached.length > 0 && seq === kanbanLoadSeqRef.current && !controller.signal.aborted && (resolveNodeId(targetRoot) || null) === snapNode) {
        displayedScope.current = scopeKey;
        applyTaskDetails(targetRoot, cached, false);
        if (seq === kanbanLoadSeqRef.current) setKanbanTasksLoading(false);
      }
      const meta = await getCachedTaskMeta(targetRoot, snapNode || undefined);
      // 增量同步带两条水位（任务更新 / 归档状态）：自动归档既不推 task.updated、
      // 也不推动 updated_at，少带 archived_after 的话缓存里的卡片永远停在「完成」列。
      const syncFilters = taskSyncFilters(meta, authoritative);
      const [details, recent] = await Promise.all([
        fetchTaskDetails(targetRoot, syncFilters, resolveNodeId(targetRoot)),
        !authoritative && meta?.newestUpdatedAt
          ? fetchTaskDetails(targetRoot, { limit: 20 }, resolveNodeId(targetRoot))
          : Promise.resolve([] as TaskDetail[]),
      ]);
      if (controller.signal.aborted || seq !== kanbanLoadSeqRef.current) { return; }
      if ((resolveNodeId(targetRoot) || null) !== snapNode) { return; }
      displayedScope.current = scopeKey;
      const tagDetails = (arr: TaskDetail[]) => { for (const d of arr) (d.task as any)._nodeId = (d.task as any)._nodeId || snapNode; };
      if (details.length > 0) { tagDetails(details); applyTaskDetails(targetRoot, details); }
      if (recent.length > 0) { tagDetails(recent); applyTaskDetails(targetRoot, recent); }
      // 只有全量响应才是权威集合：增量只含更新的行、限流只含前 20 条，
      // 拿它们去淘汰会把「没被这次响应覆盖到」的任务误删。
      if (authoritative) {
        const keepTaskIds = details.map((d) => d.task?.id);
        pruneTaskDetails(targetRoot, keepTaskIds, snapNode || undefined);
        void pruneCachedTaskDetails(targetRoot, keepTaskIds, snapNode || undefined);
        // 对账成功才记账：失败（含被新请求 abort）下一次仍走全量。
        reconciledRootsRef.current.add(scopeKey);
      }
    } catch (err) {
      if ((err as any)?.name === "AbortError") return;
      if (kanbanAbortRef.current?.signal.aborted) return;
      reportError("file.write_failed", String((err as Error)?.message || t("task.loadFailed")));
    } finally {
      if (seq === kanbanLoadSeqRef.current && !controller.signal.aborted) setKanbanTasksLoading(false);
    }
  }, [applyTaskDetails, pruneTaskDetails, t]);

  const loadTaskIndex = useTaskBoardIndex({
    ...params, loadKanbanTasks, applyTaskDetails, pruneTaskDetails,
  });

  // 刷新必须走全量：增量响应在结构上就看不见「少了谁」，删除永远刷不掉。
  const kanbanRefreshSpin = useRefreshSpin(() => loadKanbanTasks(currentRootId, true));

  const lastTaskScope = useRef<{ root: typeof currentRootId; node: typeof currentRootNodeId; board: boolean } | null>(null);
  useEffect(() => {
    const board = mainView === "board";
    const previous = lastTaskScope.current;
    const scope = { root: currentRootId, node: currentRootNodeId, board };
    lastTaskScope.current = scope;
    if (!taskScopeNeedsLoad(previous, scope)) return;
    if (board) void loadKanbanTasks(currentRootId, true);
    else void loadTaskIndex(currentRootId);
  }, [currentRootId, currentRootNodeId, mainView, loadKanbanTasks, loadTaskIndex]);

	  useEffect(() => {
	    const curNid = String(currentRootNodeIdRef.current || "").trim();
	    const allTasks = Object.values(taskDetailsById)
	      .map((detail) => detail.task)
	      .filter((task) => {
	        if (currentRootId && task.root_id !== currentRootId) return false;
	        const tid = String((task as any)._nodeId || "").trim();
	        if (tid && curNid && tid !== curNid) return false;
	        return true;
	      })
	      .sort((a, b) => String(b.updated_at || "").localeCompare(String(a.updated_at || "")));
	    setKanbanTaskCountItems(allTasks);
	    // 模板筛选已下线（Phase 1）：看板恒展示全部任务。
	    // 也不要在这里再滤终态：「已结束」那一列唯一的任务来源就是
	    // success/fail/cancelled，多滤一道，终态卡就凭空消失。
	    setKanbanTasks(allTasks);
	  }, [currentRootId, taskDetailsById]);

	  useEffect(() => {
	    if (!selectedKanbanTaskId) return;
	    if (kanbanTasks.some((task) => task.id === selectedKanbanTaskId)) return;
	    // 工作台上选中的任务往往属于**别的**项目，而 kanbanTasks 按 currentRootId 过滤，
	    // 天然不含它们 —— 不放行的话，刚弹出来的详情会被这个守卫立刻关掉。
	    // 详情已经在 taskDetailsById 里（openWorkspaceTaskDetail 灌的），选中是合法的。
	    if (workspaceOpenRef.current && taskDetailsByIdRef.current[selectedKanbanTaskId]) return;
	    setSelectedKanbanTaskId("");
	  }, [kanbanTasks, selectedKanbanTaskId]);

	  // 跨项目工作台状态与逻辑见 kanbanTaskPanel 定义前（workspaceOpen 等）

  const handleMoveKanbanTask = useCallback(async (task: KanbanTask, action: MoveKanbanAction) => {
    const rootId = task.root_id || currentRootIdRef.current;
    if (!rootId) return;
    // 卡片自带 _nodeId 时以它为准：工作台是**跨节点扇出**，同名项目（fn 与 pc
    // 都有 `docs`）在 managedRootById 里只留得下第一个，按 rootId 反查会把 fn 的
    // 卡派给 pc —— pc 那边没有这条任务，服务端回 `sql: no rows in result set`，
    // 用户看到的就是「既不能完成也不能删除」「删了还在工作台里」。
    const nodeId = taskActionNodeId(task, rootId, getNodeIdForRoot);
    try {
      // 删除任务卡：只删卡片，worktree / 分支 / 会话都不动 —— 所以它跟「取消」
      // 不是一回事（那个只改状态，卡片还在）。不可逆，点删除前先确认。
      // 删完卡片就从板上消失了，applyTaskDetails 那套「换掉这张卡的内容」帮不上忙，
      // 得让板子重拉一次（服务端还会广播 task.deleted，别的客户端也同步）。
      if (action === "delete-task") {
        const ok = await confirmDialog({
          message: t("task.deleteTaskConfirm"),
          confirmLabel: t("common.delete"),
          danger: true,
        });
        if (!ok) return;
        await deleteTask(rootId, task.id, nodeId);
        refreshWorkspaceBoard();
        return;
      }
      // 归档 / 取消归档：只换任务自己的标记，卡片在「完成/取消」与「归档」两个
      // 子组之间挪位置。applyTaskDetails 换得掉卡片内容，换不掉它落在哪个子组、
      // 以及工作台要不要还显示它 —— 所以照样重拉一次结构。
      if (action === "archive-task" || action === "unarchive-task") {
        const detail = await archiveTask(rootId, task.id, action === "archive-task", nodeId);
        applyTaskDetails(rootId, [detail]);
        refreshWorkspaceBoard();
        return;
      }
      if (action === "finish-worktree") {
        // 收尾不可逆，但按产品决定不弹确认：点击即执行，结论用 toast / WS 回执说明。
        // 服务端按真实状态分流，前端只把结论说清楚 —— 见 BeginFinishAction。
        const res = await beginTaskFinishWorktree(rootId, task.id, nodeId);
        if (res.detail) {
          applyTaskDetails(rootId, [res.detail]);
        }
        switch (res.action) {
          case "session_running":
            // 正常等待，不是失败：agent 正在回复，收尾要拆它的 cwd，得等它停。
            reportError("file.write_failed", t("task.finishWorktreeSessionRunning"), { severity: "info", recoverable: false });
            break;
          case "teardown":
            // 分支早就在主干里了，这次点的是机械清场，**同步做完了**。
            // 结论不在这里播报：服务端已经把 task.finish_teardown 推给所有客户端，
            // 由那条统一弹窗，免得同一个结论出现两种说法。板子要重拉 —— 卡片的
            // worktree 徽标从「有树」变成「已收尾」，applyTaskDetails 管不到这个。
            refreshWorkspaceBoard();
            break;
          default:
            // finish_turn_started：收尾回合已经起在任务主会话里。清场由服务端在回合
            // 成功之后自己做，结论走 WS task.finish_teardown —— 这会儿还什么都没成，
            // 不说成功。
            reportError("file.write_failed", t("task.finishWorktreeStarted"), { severity: "info", recoverable: false });
            break;
        }
        return;
      }
      const detail = action === "rebuild-worktree"
        ? await rebuildTaskWorktree(rootId, task.id, nodeId)
        : await moveTask(rootId, task.id, action, "", nodeId);
      applyTaskDetails(rootId, [detail]);
      if (detail.task.worktree_path) {
        void refreshTaskWorktreeRef.current?.(rootId, detail.task.worktree_path);
      }
      // 取消会把卡挪出当前筛选、重建 worktree 会改 worktree 徽标、重开会把卡从
      // 「已结束」挪回「待处理」—— 这些 applyTaskDetails 管不到（它只换那张卡的
      // 内容，管不了卡片在哪一列）。开始 / 终止同样是跨列（未开始→运行中、
      // 运行中→待处理），也必须整板重拉。
      // finish-worktree 不在此列：它在上面就 return 了，而清场真正落地是几秒后
      // 服务端 goroutine 里的事，那时由 WS task.finish_teardown 负责重拉。
      if (
        action === "start" ||
        action === "terminate" ||
        action === "cancel" ||
        action === "reopen" ||
        action === "rebuild-worktree"
      ) {
        refreshWorkspaceBoard();
      }
    } catch (err) {
      // 幽灵卡：服务端已经没有这条任务，卡片只是还活在缓存里。留着它，用户
      // 每点一次「完成 / 删除」都会再拿到一次 no rows —— 就地摘掉并说清楚。
      if (isTaskGoneError(err)) {
        dropKanbanTask(rootId, task.id, nodeId || String((task as any)._nodeId || ""));
        reportError("task.action_failed", t("task.goneRemoved"), { severity: "info", recoverable: false });
        return;
      }
      // 冲突要列出文件清单，不能只丢一句：仓库现在停在 MERGE_HEAD，
      // 用户得知道具体是哪些文件、然后自己去解。用轻量 toast 承载「标题 + 文件清单」，
      // 不再弹打断式模态框。
      if (err instanceof FinishWorktreeConflict) {
        reportTaskNotice(t("task.finishWorktreeConflict"), err.message, err.conflictFiles);
        return;
      }
      // 主 checkout 不干净：和冲突一样要列出文件清单 —— 那是「你自己的活还没收」，
      // 用户得知道具体是哪几个文件、然后自己去提交或暂存。
      if (err instanceof FinishWorktreeDirty) {
        reportTaskNotice(t("task.finishWorktreeDirty"), t("task.finishWorktreeDirtyHint"), err.files);
        return;
      }
      // worktree 里还有没提交的东西：合并**已经成功了**，只是目录拆不掉。
      // 同样要列文件 —— 而且要让用户知道「活已经合了」，否则他会以为白干一场。
      if (err instanceof FinishWorktreeUserChanges) {
        reportTaskNotice(t("task.finishWorktreeUserChanges"), t("task.finishWorktreeUserChangesHint"), err.files);
        return;
      }
      reportError("task.action_failed", String((err as Error)?.message || t("task.actionFailed")));
    }
  }, [applyTaskDetails, refreshWorkspaceBoard, t, getNodeIdForRoot, refreshTaskWorktreeRef, dropKanbanTask]);

  return {
    applyTaskDetails,
    pruneTaskDetails,
    dropKanbanTask,
    refreshWorkspaceBoard,
    loadKanbanTasks,
    loadTaskIndex,
    handleMoveKanbanTask,
    kanbanRefreshSpin,
  };
}
