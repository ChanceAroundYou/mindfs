import type { KanbanTask, TaskDetail } from "../services/tasks";
import { reportError } from "../services/net/error";
import type { RealtimeEventsContext } from "./useRealtimeEventsContext";
import { reportTaskNotice } from "./taskNotice";
import type { IndexedTaskDetail } from "../services/task/indexProjection";
import { invalidateTaskIndex } from "../services/task/indexFlight";

export function createRealtimeWsTaskHandlers(ctx: RealtimeEventsContext) {
  const {
    refs: { currentRootIdRef, currentRootNodeIdRef, taskDetailsByIdRef, workspaceOpenRef },
    actions: {
      applyTaskDetails, pruneTaskDetails, refreshTaskWorktree, refreshWorkspaceBoard,
      playNotificationSound,
    },
    values: { t },
  } = ctx;
  return {
      "task.updated": (event: any, payload: any) => {
          // 工作台是跨项目视图：它要显示所有项目的任务，只听 currentRootId 会让
          // 「在别处把任务点完成，工作台卡片不变」——taskDetailsById 不动，
          // 依赖它的整包重拉 effect 也不触发。板态仍只收当前项目，免得污染项目看板。
          if (
            typeof payload?.root_id === "string" &&
            (workspaceOpenRef.current || payload.root_id === currentRootIdRef.current) &&
            typeof payload?.task?.id === "string"
          ) {
            // 跨节点隔离：同名项目在另一节点的任务推送不污染当前视图
            const payloadNid = String((payload as any)?.nodeId || (payload as any)?._nodeId || (payload as any)?.task?._nodeId || "").trim();
            const curNid = String(currentRootNodeIdRef.current || "").trim();
            if (payloadNid && curNid && payloadNid !== curNid) { return; }
            invalidateTaskIndex(payload.root_id, payload.task.id, false, payloadNid);
            const nextTask = payload.task as KanbanTask;
            const detail = payload.detail as TaskDetail | undefined;
            // 「等你在任务里动手」从无到有时响一声。统一 pending_asks 按新增 id
            // 判定，移除/重复下发不响；action_gate 由全局待办 store 提示，避免双响。
            // pending_approval 只在统一列表为空时兼容旧服务端。
            const prevAsks = taskDetailsByIdRef.current[nextTask.id]?.task?.pending_asks || [];
            const nextAsks = nextTask.pending_asks || [];
            const prevAskIds = new Set(prevAsks.map((ask) => String(ask.id || "")).filter(Boolean));
            const newAskAppeared = nextAsks.some((ask) => {
              const id = String(ask.id || "").trim();
              // action_gate is notified from the global pending-asks snapshot;
              // handling it here too would make the same local approval ring twice.
              return !!id && ask.source !== "action_gate" && !prevAskIds.has(id);
            });
            const prevApprovalId = String(taskDetailsByIdRef.current[nextTask.id]?.task?.pending_approval?.activity_id || "");
            const nextApprovalId = String(nextTask.pending_approval?.activity_id || "");
            const approvalAppeared = nextAsks.length > 0
              ? newAskAppeared
              : nextApprovalId !== "" && nextApprovalId !== prevApprovalId;
            // 归档/取消归档是结构变化：卡片在「完成/取消」与「归档」两组之间挪位置，
            // 工作台更是按 archived_at 在 SQL 层过滤。applyTaskDetails 只换卡片内容，
            // 换不掉它落在哪一组、也换不掉工作台上还该不该有它 —— 必须重拉一次扇出。
            // 自动归档那一拍没有任何 HTTP 响应，这条推送是界面唯一的通知源。
            const archivedBefore = String(taskDetailsByIdRef.current[nextTask.id]?.task?.archived_at || "");
            const archivedAfter = String(nextTask.archived_at || "");
            if (detail?.task?.id) {
              applyTaskDetails(payload.root_id, [detail]);
            } else {
              const current = taskDetailsByIdRef.current[nextTask.id];
              const incomplete = !current || !!(current as IndexedTaskDetail)._indexOnly;
              applyTaskDetails(payload.root_id, [{
                task: nextTask,
                events: current?.events || [],
                ...(incomplete ? { _indexOnly: true, _liveTask: true } : {}),
              }], !incomplete);
            }
            if (archivedBefore !== archivedAfter) {
              refreshWorkspaceBoard();
            }
            if (approvalAppeared) {
              playNotificationSound("intervene");
            }
            if (nextTask.worktree_path) {
              void refreshTaskWorktree(payload.root_id, nextTask.worktree_path, false);
            }
          }
      },
      "task.finish_teardown": (event: any, payload: any) => {
          // 收尾段成功之后，服务端在**自己的** goroutine 里做清场（拆目录 → 删分支
          // → 搬会话）。那条路没有任何 HTTP 响应会回来，界面唯一能知道结果的
          // 就是这一条推送 —— 不接的话收尾就变成「点了没反应，徽标悄悄变了」。
          if (typeof payload?.root_id !== "string" || typeof payload?.task_id !== "string") {
            return;
          }
          // 清场会清空 worktree_path，任务因此可能不该再挂在工作台的任何筛选下 ——
          // 那是结构变化，只能靠重拉扇出看得见（task.updated 只换卡上的内容）。
          if (workspaceOpenRef.current) {
            refreshWorkspaceBoard();
          }
          const conflicts: string[] = Array.isArray(payload.conflict_files)
            ? payload.conflict_files.map(String).filter(Boolean)
            : [];
          const dirtyFiles: string[] = Array.isArray(payload.dirty_files)
            ? payload.dirty_files.map(String).filter(Boolean)
            : [];
          const userChanges: string[] = Array.isArray(payload.user_changes)
            ? payload.user_changes.map(String).filter(Boolean)
            : [];
          const lines: string[] = [];
          const result = payload.result;
          // 共享 worktree：这次只解绑，没有合并、没有拆目录。必须先说这一句 ——
          // 否则下面那些「目录已拆 / 分支已删」全不出现，界面看起来像什么都没发生。
          if (result?.reference_released) {
            lines.push(t("task.finishWorktreeShared", { count: String(result.remaining_references ?? 0) }));
          }
          if (result?.commit) lines.push(String(result.commit));
          if (result?.worktree_removed) lines.push(t("task.finishWorktreeRemoved"));
          // 目录本体（含 git 不跟踪的 .mindfs/ .omc/ .claude/）也删掉了 —— 这是收尾
          // 「这个目录不再需要」的落地证据，和「git 拆了 worktree」是两件事。
          if (result?.worktree_dir_removed) lines.push(t("task.finishWorktreeDirRemoved"));
          if (result?.branch_deleted) lines.push(t("task.finishWorktreeBranchDeleted"));
          if (result?.branch_skip_reason) lines.push(String(result.branch_skip_reason));
          if (result?.dir_remove_reason) lines.push(t("task.finishWorktreeDirKept", { reason: String(result.dir_remove_reason) }));
          for (const orphan of (result?.orphans || []) as Array<{ path: string; files?: string[] }>) {
            lines.push(t("task.finishWorktreeOrphan", { path: orphan.path }));
          }
          // 顺手清掉的空壳（只剩工具状态目录）和搬回来的附件都要报出来 ——
          // 「它删了什么 / 搬了什么」不报，用户只会觉得东西凭空消失了。
          for (const removed of (result?.removed_orphans || []) as string[]) {
            lines.push(t("task.finishWorktreeOrphanRemoved", { path: removed }));
          }
          const migrated = (result?.migrated_uploads || []) as string[];
          if (migrated.length > 0) {
            lines.push(t("task.finishWorktreeUploadsMoved", { files: migrated.join(", ") }));
          }
          for (const change of userChanges) lines.push(change);
          const note = String(payload.note || "").trim();
          if (note) lines.push(note);
          const sessionWarning = String(payload.session_warning || "").trim();
          if (sessionWarning) lines.push(sessionWarning);

          if (payload.error) {
            // 合并撞上冲突：仓库停在 MERGE_HEAD，worktree 和分支都还在、代码没丢，
            // 但要人工解 —— 列出文件，别只丢一句「合并失败」。
            if (conflicts.length > 0) {
              reportTaskNotice(t("task.finishWorktreeConflict"), String(payload.error), conflicts);
            } else if (dirtyFiles.length > 0) {
              // 主 checkout 有未提交改动：那不是「收尾炸了」，是「你自己的活还没收」。
              // 同样要列文件 —— 用户得知道是哪几个，才能去提交或暂存。
              reportTaskNotice(t("task.finishWorktreeDirty"), t("task.finishWorktreeDirtyHint"), dirtyFiles);
            } else if (userChanges.length > 0) {
              // worktree 里还有没提交的东西：合并**已经成功了**，只是目录拆不掉。
              // 这条最容易让人误判成「白干了一场」—— 所以文案必须点明「合并已成功」。
              reportTaskNotice(t("task.finishWorktreeUserChanges"), t("task.finishWorktreeUserChangesHint"), userChanges);
            } else {
              reportError("task.action_failed", String(payload.error), { severity: "error", recoverable: true });
            }
            return;
          }
          // 成功：info 档（accent 色、自动消失）而不是红的错误色 —— 这是个好消息，
          // 红色会让用户以为收尾炸了，反而不敢去动那个已经拆掉的目录。
          reportError("task.action_failed", lines.length > 0 ? lines.join(" / ") : t("task.finishWorktreeDone"), {
            severity: "info",
            recoverable: false,
          });
      },
      "task.deleted": (event: any, payload: any) => {
          // 后端一直在发（appcontext.go 的 TaskDeleted），前端却从来没接过：
          // 删掉的任务会一直挂在看板和工作台上，直到用户手动重拉一次。
          const taskId = String(payload?.task_id || "").trim();
          const rootId = String(payload?.root_id || "").trim();
          if (!taskId || !rootId) {
            return;
          }
          const payloadNid = String(payload?.nodeId || payload?._nodeId || "").trim();
          const curNid = String(currentRootNodeIdRef.current || "").trim();
          if (payloadNid && curNid && payloadNid !== curNid) return;
          invalidateTaskIndex(rootId, taskId, true, payloadNid);
          // 摘内存：keep 集合 = 现有全部 id 减去这一个。pruneTaskDetails 内部按 rootId
          // 划定作用域，别的项目不会被误伤。选中态不用管 —— 摘掉之后
          // selectedKanbanTask 解析成 null、面板自己关掉，既有守卫再把 id 清干净。
          pruneTaskDetails(
            rootId,
            Object.keys(taskDetailsByIdRef.current).filter((id) => id !== taskId),
          );
          // 卡片「还在不在」是结构问题，getLiveTask 那条就地更新路径看不见它。
          if (workspaceOpenRef.current) {
            refreshWorkspaceBoard();
          }
      },
  };
}
