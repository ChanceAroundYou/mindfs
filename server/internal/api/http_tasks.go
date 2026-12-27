package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"mindfs/server/internal/kanban"

	"github.com/go-chi/chi/v5"
)

func (h *HTTPHandler) handleKanbanTasksList(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.kanbanService(w)
	if !ok {
		return
	}
	rootID := r.URL.Query().Get("root")
	opts := kanban.ListTasksOptions{
		Status: r.URL.Query().Get("status"),
		TaskID: strings.TrimSpace(r.URL.Query().Get("task_id")),
		After:  r.URL.Query().Get("after"),
		Before: r.URL.Query().Get("before"),
		// 归档状态有自己的水位：归档不推动 updated_at（看板排序键），
		// 只按 after 取增量，归档过的行永远不会回到客户端。
		ArchivedAfter: r.URL.Query().Get("archived_after"),
	}
	switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get("archived"))) {
	case "", "all":
	case "only":
		opts.ArchivedOnly = true
	case "exclude":
		opts.ExcludeArchived = true
	default:
		respondError(w, http.StatusBadRequest, errInvalidRequest("archived must be one of all, only, exclude"))
		return
	}
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 0 {
			respondError(w, http.StatusBadRequest, errInvalidRequest("invalid limit"))
			return
		}
		opts.Limit = limit
	}
	if raw := strings.TrimSpace(r.URL.Query().Get("task_number")); raw != "" {
		taskNumber, err := strconv.Atoi(strings.TrimPrefix(raw, "#"))
		if err != nil || taskNumber <= 0 {
			respondError(w, http.StatusBadRequest, errInvalidRequest("invalid task_number"))
			return
		}
		opts.TaskNumber = taskNumber
	}
	var items any
	var err error
	index := r.URL.Query().Get("projection") == "index"
	if index {
		var tasks []kanban.Task
		tasks, err = svc.ListTasks(r.Context(), rootID, opts)
		if err == nil {
			details := make([]kanban.TaskDetail, len(tasks))
			for i := range tasks {
				details[i].Task = tasks[i]
			}
			err = h.attachTaskPendingAsks(r.Context(), rootID, details)
			for i := range details {
				tasks[i] = details[i].Task
			}
		}
		items = tasks
	} else {
		var details []kanban.TaskDetail
		details, err = svc.ListTaskDetails(r.Context(), rootID, opts)
		if err == nil {
			err = h.attachTaskPendingAsks(r.Context(), rootID, details)
		}
		items = details
	}
	if err != nil {
		// 登录态丢失时请求不带 user=，服务端回落主账户；主账户注册表没有这个
		// root 就是「root not found」。读路径按既有约定回 404，文案带上账户与
		// 节点线索（与建任务路径同款诊断，G-QL / G-ZI），不再回裸 400。
		if strings.Contains(err.Error(), "root not found") {
			respondError(w, http.StatusNotFound, h.enrichRootNotFoundError(err, rootID, r.URL.Query().Get(userQueryParam)))
			return
		}
		respondError(w, http.StatusBadRequest, err)
		return
	}
	// 看板列表：任务自带 events 审计记录，载荷随任务数线性增长，**不能**套
	// respondJSONList 瘦身。只做协商。
	if index {
		respondJSONConditional(w, r, map[string]any{"items": items, "projection": "index"})
		return
	}
	respondJSONConditional(w, r, map[string]any{"items": items})
}

// enrichRootNotFoundError 给「root not found」补上账户与节点线索（G-QL）。
// 账户只在本节点数据面解析：陌生或缺失的 user= 会得到主账户 / 空注册表，接着
// root 查不到。原文案只说 root not found，调用方误以为路由/编码坏了，实际要
// 先核对 user 与目标节点。非 root not found 错误原样返回。
func (h *HTTPHandler) enrichRootNotFoundError(err error, rootID, userQuery string) error {
	errText := err.Error()
	if !strings.Contains(errText, "root not found") {
		return err
	}
	ids := make([]string, 0, 8)
	if h.AppContext != nil {
		for _, root := range h.AppContext.ListRoots() {
			if id := strings.TrimSpace(root.ID); id != "" {
				ids = append(ids, id)
			}
		}
	}
	hint := "no roots registered on this node; run `mindfs root add <path>`"
	if len(ids) > 0 {
		hint = "registered roots: " + strings.Join(ids, ", ")
	}
	errText = fmt.Sprintf("%s (root_id=%s, user=%s; %s; check ?user= and the target node)",
		errText, rootID, userQuery, hint)
	return errors.New(errText)
}

func (h *HTTPHandler) handleKanbanTaskCreate(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.kanbanService(w)
	if !ok {
		return
	}
	var req struct {
		RootID string `json:"root_id"`
		Input  string `json:"input"`
		Name   string `json:"name"`
		// 首条留言显式选择的 Agent / 模型 / 档位；空值沿用主会话默认。
		Agent              string `json:"agent"`
		Model              string `json:"model"`
		Effort             string `json:"effort"`
		FastService        string `json:"fast_service"`
		AgentMode          string `json:"agent_mode"`
		CreateWorktree     bool   `json:"create_worktree"`
		WorktreeBranchMode string `json:"worktree_branch_mode"`
		WorktreeBranch     string `json:"worktree_branch"`
		// 缺省（nil）按 true 处理：老客户端不传这个字段时行为不变。
		StartImmediately *bool `json:"start_immediately"`
		ProjectDefault   bool  `json:"project_default"`
		// 首条留言的工作流选择，语义与 POST /api/tasks/{id}/activities 一致。
		WorkflowChoice    string `json:"workflow_choice"`
		WorkflowVersionID string `json:"workflow_version_id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid json body"))
		return
	}
	if choice := strings.TrimSpace(req.WorkflowChoice); choice != "" {
		valid := false
		for _, candidate := range activityWorkflowChoices {
			if choice == candidate {
				valid = true
				break
			}
		}
		if !valid {
			respondError(w, http.StatusBadRequest, errInvalidRequest(fmt.Sprintf(
				"invalid workflow_choice %q (allowed: %s; a local draft needs workflow_choice=specified and workflow_version_id=<id>:draft-rN)",
				choice, strings.Join(activityWorkflowChoices, ", "))))
			return
		}
	}
	create := kanban.CreateTaskInput{
		Wake:               taskWakeTarget(r, req.RootID),
		RootID:             req.RootID,
		Input:              req.Input,
		Name:               req.Name,
		Agent:              req.Agent,
		Model:              req.Model,
		Effort:             req.Effort,
		FastService:        req.FastService,
		Mode:               req.AgentMode,
		CreateWorktree:     req.CreateWorktree,
		WorktreeBranchMode: req.WorktreeBranchMode,
		WorktreeBranch:     req.WorktreeBranch,
		StartImmediately:   req.StartImmediately,
		WorkflowChoice:     req.WorkflowChoice,
		WorkflowVersionID:  req.WorkflowVersionID,
	}
	if h.createWorkspaceTask(w, r, create, false) {
		return
	}
	detail, err := svc.CreateTask(r.Context(), create)
	if err != nil {
		respondError(w, http.StatusBadRequest, h.enrichRootNotFoundError(err, req.RootID, r.URL.Query().Get(userQueryParam)))
		return
	}
	h.broadcastTaskUpdated(req.RootID, detail)
	respondJSON(w, http.StatusOK, h.withTaskWake(r, detail))
}

func (h *HTTPHandler) handleKanbanTaskRunNow(w http.ResponseWriter, r *http.Request) {
	if lifecycleForwarded(r) {
		h.handleLifecyclePermitTaskStart(w, r, "run-now")
		return
	}
	h.handleKanbanTaskMove(w, r, "run-now")
}

func (h *HTTPHandler) handleKanbanTaskComplete(w http.ResponseWriter, r *http.Request) {
	h.handleKanbanTaskMove(w, r, "complete")
}

func (h *HTTPHandler) handleKanbanTaskCancel(w http.ResponseWriter, r *http.Request) {
	h.handleKanbanTaskMove(w, r, "cancel")
}

func (h *HTTPHandler) handleKanbanTaskFail(w http.ResponseWriter, r *http.Request) {
	h.handleKanbanTaskMove(w, r, "fail")
}

// handleKanbanTaskReopen 把完成 / 失败 / 取消的任务放回「待处理」，让这条对话
// 继续。终态是封板，封错了（点早了 / 一次偶发失败 / 取消后改主意）得有出路。
func (h *HTTPHandler) handleKanbanTaskReopen(w http.ResponseWriter, r *http.Request) {
	h.handleKanbanTaskMove(w, r, "reopen")
}

// handleKanbanTaskStart 对应「未开始」卡片/详情上的「开始」：发出排队留言，任务
// 随之进入运行中。
func (h *HTTPHandler) handleKanbanTaskStart(w http.ResponseWriter, r *http.Request) {
	if lifecycleForwarded(r) {
		h.handleLifecyclePermitTaskStart(w, r, "start")
		return
	}
	h.handleKanbanTaskMove(w, r, "start")
}

// handleKanbanTaskTerminate 对应「运行中」卡片/详情上的「终止」：停掉在跑的会话
// 与工作流，任务回到「待处理」（不是取消 —— 用户还可以接着说话）。
func (h *HTTPHandler) handleKanbanTaskTerminate(w http.ResponseWriter, r *http.Request) {
	h.handleKanbanTaskMove(w, r, "terminate")
}

// handleKanbanTaskDelete 删掉一张任务卡（终态任务的「删除」按钮）。
//
// 与「取消」是两回事：取消只改状态，卡片还留在板上；删除把它从板上拿走。
// 只删卡片 —— worktree / 分支 / 会话都不动。
//
// root_id 走 query 而不是 body：DELETE 带 body 不是所有中间层都转发，
// 而这个接口只吃一个 id 参数，query 更省事也更直白。
func (h *HTTPHandler) handleKanbanTaskDelete(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.kanbanService(w)
	if !ok {
		return
	}
	rootID := strings.TrimSpace(r.URL.Query().Get("root_id"))
	taskID := strings.TrimSpace(chi.URLParam(r, "id"))
	if rootID == "" || taskID == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("root_id and id required"))
		return
	}
	if err := svc.DeleteTask(r.Context(), kanban.MoveInput{RootID: rootID, TaskID: taskID}); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, sql.ErrNoRows) {
			status = http.StatusNotFound
		}
		respondError(w, status, err)
		return
	}
	// 广播给所有客户端：卡片「还在不在」是结构问题，就地更新那条路径看不见它。
	if h.AppContext != nil {
		h.AppContext.TaskDeleted(rootID, taskID)
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleKanbanTaskRebuildWorktree 重建已删除的任务 worktree（显式入口，不自动触发）。
func (h *HTTPHandler) handleKanbanTaskRebuildWorktree(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.kanbanService(w)
	if !ok {
		return
	}
	var req struct {
		RootID string `json:"root_id"`
		Reason string `json:"reason"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req)
	rootID := strings.TrimSpace(req.RootID)
	taskID := strings.TrimSpace(chi.URLParam(r, "id"))
	if rootID == "" || taskID == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("root_id and id required"))
		return
	}
	detail, err := svc.RebuildTaskWorktree(r.Context(), kanban.MoveInput{
		RootID: rootID,
		TaskID: taskID,
		Reason: strings.TrimSpace(req.Reason),
	})
	// 重建失败（典型是分支还在、-b 报 branch already exists）已经把原因记到任务上了，
	// 卡片会渲染 last_error，所以这里回详情而不是裸 400 —— 前端一次刷新就能看到。
	if err != nil {
		respondJSON(w, http.StatusOK, detail)
		return
	}
	h.broadcastTaskUpdated(rootID, detail)
	respondJSON(w, http.StatusOK, detail)
}

// handleKanbanTaskFinishWorktree 收尾任务在 worktree 里的活：合回主 checkout →
// 拆 worktree → 删分支 → 列残留。
//
// 冲突走 409 而不是 400：合并撞上冲突是「需要人工处理」，不是「请求写错了」。
// body 里带 conflict_files 让前端能列出可点的文件清单 —— 冲突要人工解决这件事
// 藏在一句 error 字符串里等于没有。
func (h *HTTPHandler) handleKanbanTaskFinishWorktree(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.kanbanService(w)
	if !ok {
		return
	}
	var req struct {
		RootID       string `json:"root_id"`
		Target       string `json:"target"`
		DeleteBranch bool   `json:"delete_branch"`
		PruneOrphans bool   `json:"prune_orphans"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req)
	rootID := strings.TrimSpace(req.RootID)
	taskID := strings.TrimSpace(chi.URLParam(r, "id"))
	if rootID == "" || taskID == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("root_id and id required"))
		return
	}
	result, err := svc.FinishTaskWorktree(r.Context(), kanban.FinishWorktreeInput{
		RootID:       rootID,
		TaskID:       taskID,
		Target:       strings.TrimSpace(req.Target),
		DeleteBranch: req.DeleteBranch,
		PruneOrphans: req.PruneOrphans,
	})
	// 合并已经成功、只是后面某步失败时（典型：worktree 里有未跟踪的 .mindfs/
	// 会话库，git worktree remove 拒绝），result 带着已完成的进度一起回去，
	// 前端能显示「合并已完成，卡在拆 worktree」而不是笼统一句失败。
	// 三类「需要人处理」的失败走 409 并带上结构化清单，其余（root/task 找不到、
	// worktree 身份对不上）走 400。清单**不进句子** —— 那是 UI 列表渲染的输入，
	// 拼进 error 字符串的话三十个文件就是一句读不完的话。
	var conflict *kanban.FinishWorktreeConflict
	if errors.As(err, &conflict) {
		respondJSON(w, http.StatusConflict, map[string]any{
			"error":          conflict.Error(),
			"conflict_files": conflict.ConflictFiles,
			"output":         conflict.Output,
			"result":         result,
		})
		return
	}
	var dirty *kanban.FinishWorktreeDirty
	if errors.As(err, &dirty) {
		respondJSON(w, http.StatusConflict, map[string]any{
			"error":       dirty.Error(),
			"dirty_files": dirty.Files,
			"result":      result,
		})
		return
	}
	var userChanges *kanban.FinishWorktreeUserChanges
	if errors.As(err, &userChanges) {
		respondJSON(w, http.StatusConflict, map[string]any{
			"error":        userChanges.Error(),
			"user_changes": userChanges.Files,
			"result":       result,
		})
		return
	}
	if err != nil {
		// 400 而不是 500：到这里的错是「root/task 找不到」「worktree 身份对不上」
		// 这类请求本身不成立，和同文件里 next/run-now 等动词一个口径（它们也是 400）。
		// 回 500 会让前端按「服务端炸了」处理，还顺带吐一个全零的 result 出去。
		respondJSON(w, http.StatusBadRequest, map[string]any{
			"error":  err.Error(),
			"result": result,
		})
		return
	}
	// 广播已经在 service 末尾做过（Runner.TaskUpdated → task.updated），这里不再重复。
	respondJSON(w, http.StatusOK, result)
}

func (h *HTTPHandler) handleKanbanTaskMove(w http.ResponseWriter, r *http.Request, action string) {
	svc, ok := h.kanbanService(w)
	if !ok {
		return
	}
	var req struct {
		RootID string `json:"root_id"`
		Reason string `json:"reason"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req)
	in := kanban.MoveInput{RootID: req.RootID, TaskID: chi.URLParam(r, "id"), Reason: req.Reason}
	var (
		detail kanban.TaskDetail
		err    error
	)
	switch action {
	case "run-now":
		detail, err = svc.RunNow(r.Context(), in)
	case "complete":
		detail, err = svc.Complete(r.Context(), in)
	case "cancel":
		detail, err = svc.Cancel(r.Context(), in)
	case "fail":
		detail, err = svc.Fail(r.Context(), in)
	case "reopen":
		detail, err = svc.Reopen(r.Context(), in)
	case "start":
		// 「开始」与 run-now 同义：它把排队中的第一条留言发出去、任务随之进入
		// 运行中。多一个路由名是为了让卡片/详情按钮的语义直接落在 API 上。
		detail, err = svc.RunNow(r.Context(), in)
	case "terminate":
		// 一版弃用别名：stop 已统一为 pause（可恢复中间态）。
		w.Header().Set("Deprecation", "true")
		w.Header().Set("Warning", `299 - "task terminate is deprecated; use pause"`)
		detail, err = svc.Terminate(r.Context(), in)
	default:
		err = errInvalidRequest("unsupported task action")
	}
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	h.broadcastTaskUpdated(req.RootID, detail)
	respondJSON(w, http.StatusOK, detail)
}

func (h *HTTPHandler) handleKanbanTaskRename(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.kanbanService(w)
	if !ok {
		return
	}
	var req struct {
		RootID string `json:"root_id"`
		Name   string `json:"name"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid json body"))
		return
	}
	detail, err := svc.RenameTask(r.Context(), req.RootID, chi.URLParam(r, "id"), req.Name)
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	h.broadcastTaskUpdated(req.RootID, detail)
	// 任务名与会话名双向绑定：任务改名把名字同步到绑定的全部会话
	//（请求返回后再同步的小尾巴用 WithoutCancel，避免 response 结束即 ctx 取消）。
	go h.bindTaskSessionNames(context.WithoutCancel(r.Context()), req.RootID, detail)
	respondJSON(w, http.StatusOK, detail)
}

// bindTaskSessionNames（任务→会话）：任务绑定到的所有 agent 会话统一改成
// 「任务名 / #编号」——和建会话那步（EnsureAgentSession）同一条派生，改名不丢后缀。
// 名字从 detail 现场派生，不接调用方的裸名入参。
// 单个会话改名失败（会话被删等）不影响其余，也不让任务改名本身失败。
// syncTaskNameFromSession（会话→任务）：任务主会话改名时同步任务名。
// detachTaskFromSession（会话→任务）：会话被删除时，把任务里指向这些 key 的
// main_session_key / StageRun.session_key 清空并留痕，避免任务跳进空会话。
//
// 与 syncTaskNameFromSession 同一层同一形状：usecase 只管会话树，跨层协调放在 HTTP 层。
// keys 要传整棵被删子树的 key，不只是被点的那个 —— 子会话也可能绑着别的任务。
