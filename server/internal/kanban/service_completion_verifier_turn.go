package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

// completionVerifierKey 是复核会话与结论复用的身份：同一 (任务, Run, 缺口) 只
// 复核一次。会话 key 直接进会话文件名，所以不用 ':'（Windows 上非法）。
func completionVerifierKey(taskID, runID, reportHash string) string {
	target := strings.TrimSpace(runID)
	if target == "" {
		target = "direct"
	}
	hash := strings.TrimSpace(reportHash)
	if len(hash) > 8 {
		hash = hash[:8]
	}
	if hash == "" {
		hash = "none"
	}
	return completionVerifierSessionPrefix + strings.TrimSpace(taskID) + "-" + target + "-" + hash
}

// parseVerifierVerdict 只认严格 JSON。模型多说一句、包一层解释、或者干脆跑题，
// 一律 uncertain —— 复核读不懂的输出不能当通过，也不能当失败（失败会消耗补做
// 预算并让 Router 去重试根本不存在的缺口）。
func parseVerifierVerdict(raw string) (verdict string, findings []string, err error) {
	body := strings.TrimSpace(raw)
	if start, end := strings.Index(body, "{"), strings.LastIndex(body, "}"); start >= 0 && end > start {
		body = body[start : end+1]
	}
	var payload struct {
		Verdict  string   `json:"verdict"`
		Findings []string `json:"findings"`
		Missing  []string `json:"missing"`
	}
	if unmarshalErr := json.Unmarshal([]byte(body), &payload); unmarshalErr != nil {
		return CompletionVerdictUncertain, nil, fmt.Errorf("复核输出不是 JSON: %w", unmarshalErr)
	}
	findings = append(findings, payload.Findings...)
	findings = append(findings, payload.Missing...)
	switch strings.ToLower(strings.TrimSpace(payload.Verdict)) {
	case CompletionVerdictPass:
		return CompletionVerdictPass, findings, nil
	case CompletionVerdictFail:
		return CompletionVerdictFail, findings, nil
	case CompletionVerdictUncertain:
		return CompletionVerdictUncertain, findings, nil
	default:
		return CompletionVerdictUncertain, findings, fmt.Errorf("复核结论 %q 不在 pass/fail/uncertain 里", payload.Verdict)
	}
}

// completionNeedsVerifier 判断「机检不通过」是不是该交给独立复核。
//
// 有契约且契约项不通过时是硬证据，不再问模型（模型推翻机检只会让证据门失效）。
// 没有契约（直连任务 / 未声明证据的工作流）才退到复核；契约显式写了
// verify_when_unverifiable=false 的，按声明直接驳回。
func completionNeedsVerifier(run *WorkflowRun, report CompletionReport) bool {
	if report.Passed {
		return false
	}
	// 有契约且契约项硬性不过 → 不问模型。但验收项点名要「独立复核结论」时
	// 是例外：那正是复核存在的意义（W1 T3）。
	if report.Contract && !report.AcceptanceNeedsVerification {
		return false
	}
	if run != nil && run.Graph.Completion != nil {
		if allow := run.Graph.Completion.VerifyWhenUnverifiable; allow != nil && !*allow {
			return false
		}
	}
	return true
}

// beginCompletionVerification 是 apply 里的复核分支：写 verifying 行、留一条可见
// 说明、起后台复核，然后立即返回。apply 的调用方是 Router 回合，不能在这里等。
func (s *Service) beginCompletionVerification(ctx context.Context, store *TaskStore, task Task, run *WorkflowRun, report CompletionReport, decision RouterDecision, summary string) error {
	runID := ""
	if run != nil {
		runID = run.ID
	}
	key := completionVerifierKey(task.ID, runID, completionGapHash(report))
	repairsUsed := 0
	existing, found, err := store.GetTaskCompletion(ctx, task.ID)
	if err != nil {
		return err
	}
	if found && existing.Status == CompletionStatusCompleted {
		// 这一轮任务已经收尾了。后来的完成声明不能把记录从 completed 拉回 verifying：
		// upsert 会覆盖状态，于是「复核通过」的结论被一轮新声明改成「复核中」，再判
		// 阻塞后库里就留下 verdict=pass + status=blocked 这种自相矛盾的行。
		s.noteCompletionSystemRow(ctx, store, task, "completion-already-settled:"+decision.ID,
			"任务已经完成并收尾，这一轮完成声明不再重开复核。",
			decision.ID, ActivitySeverityInfo, ActivityClassProgress)
		return nil
	}
	if found {
		repairsUsed = existing.RepairsUsed
		if existing.RunID != runID {
			repairsUsed = 0
		}
		if existing.VerifierKey == key && existing.VerifierVerdict != "" {
			// 同一缺口已经有结论：不再问一次模型，直接按结论办。
			return s.applyVerifierVerdict(ctx, store, task, run, report, decision, summary, existing.VerifierVerdict, nil, false)
		}
	}
	if err := store.UpsertTaskCompletion(ctx, TaskCompletion{
		TaskID:      task.ID,
		RunID:       runID,
		Status:      CompletionStatusVerifying,
		ReportJSON:  completionReportJSON(report),
		VerifierKey: key,
		DecisionID:  decision.ID,
		RepairsUsed: repairsUsed,
		UpdatedAt:   time.Now().UTC(),
	}); err != nil {
		return err
	}
	s.noteCompletionSystemRow(ctx, store, task, "completion-verifying:"+decision.ID,
		"完成声明已受理：这一轮没有可机检的完成契约，正在独立复核（只读会话，通常几分钟；持续有进展就不会被切断）。复核通过就自动收尾，不通过会告诉你还差什么。",
		decision.ID, ActivitySeverityInfo, ActivityClassProgress)
	s.startCompletionVerification(task.ID, runID, decision.ID)
	return nil
}

// startCompletionVerification 起后台复核。用独立 ctx：Router 回合结束后回合 ctx
// 就被取消，复核会跟着死。这里只设总上限；「卡住」由回合层的空闲判据
// （RouterAgentRequest.Timeout）负责，避免仍在产出时被硬切。
func (s *Service) startCompletionVerification(taskID, runID, decisionID string) {
	if s == nil {
		return
	}
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[completion-verifier] panic task=%s decision=%s: %v", taskID, decisionID, r)
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), completionVerifierMaxRuntime)
		defer cancel()
		if err := s.verifyCompletion(ctx, taskID, runID, decisionID); err != nil {
			log.Printf("[completion-verifier] task=%s decision=%s: %v", taskID, decisionID, err)
		}
	}()
}

// verifyCompletion 是复核的后台主体。它自己重读任务、Run、决策与报告：后台
// goroutine 里没有 apply 时刻的内存态，重启后也不需要（重启会把 verifying 收口）。
func (s *Service) verifyCompletion(ctx context.Context, taskID, runID, decisionID string) error {
	store, task, err := s.locateCompletionTask(ctx, taskID)
	if err != nil {
		return err
	}
	decision, err := s.loadCompletionDecision(ctx, store, task, decisionID)
	if err != nil {
		return err
	}
	run, err := s.completionRunByID(ctx, store, runID)
	if err != nil {
		return err
	}
	report, err := s.EvaluateCompletion(ctx, store, task, run)
	if err != nil {
		return err
	}
	summary := completionClaimSummary(decision)
	key := completionVerifierKey(task.ID, runID, completionGapHash(report))

	if reason, err := s.completionVerifierStaleReason(ctx, store, task, run); err != nil {
		return err
	} else if reason != "" {
		// 复核还没开始，这一轮就已经不在了：不必再花一轮模型。
		s.markVerifierVerdictStale(ctx, store, task, decision, reason)
		return nil
	}

	if report.Passed && report.Contract {
		// 契约在复核回来之前就对上了（例如补做刚跑完）：直接收尾，不必问模型。
		// 没有契约 / 直连任务不在此列 —— 那时 Passed 只代表「对话收尾了」，
		// 恰恰是复核要判的那件事。
		return s.commitCompletion(ctx, store, task, run, report, summary, decision.ID)
	}
	raw, turnErr := s.runCompletionVerifierTurn(ctx, store, task, run, report, summary, key)
	if turnErr != nil {
		// 收尾不能再用回合 ctx：复核失败最常见的原因就是它已经超时/被取消
		// （2026-11-25 120 秒硬切现场），此时用同一个 ctx 写「复核不可用」系统行、
		// 把任务转 waiting_user 都会失败，且 SQL 错误被静默吞掉 —— 界面于是永远
		// 停在「正在独立复核」。这里换成脱离取消的 ctx，并显式关掉被放弃的运行时。
		s.closeAbandonedVerifierRuntime(ctx, task, key)
		fallbackCtx, cancelFallback := completionVerifierFallbackContext(ctx)
		defer cancelFallback()
		s.noteCompletionSystemRow(fallbackCtx, store, task, "completion-verifier-unavailable:"+decision.ID,
			"独立复核不可用（"+turnErr.Error()+"）：这是系统故障，不是待用户判断的完成证据；按未完成处理，请重试核对。",
			decision.ID, ActivitySeverityError, ActivityClassDiagnostic)
		s.parkForUser(fallbackCtx, store, task)
		// 复核根本没跑起来，验收项也必须改文案。否则 evidence_class=
		// independent_verification 的项永远停在「等待独立复核结论」——
		// 那句话既像还在处理、又永远不会再被处理（本机 live 库 4 条 blocked
		// 行 verifier_verdict 为空、6 个验收项文案还是「等待」）。
		report = markAcceptanceVerdict(report, "独立复核没能跑起来："+turnErr.Error())
		return s.blockCompletion(fallbackCtx, store, task, run, report, decision)
	}
	verdict, findings, parseErr := parseVerifierVerdict(raw)
	if parseErr != nil {
		log.Printf("[completion-verifier] task=%s decision=%s: %v", task.ID, decision.ID, parseErr)
	}
	// 回合正常返回时 ctx 通常还活着，但它可能恰好压在总上限上：回合刚返回、ctx 随即
	// 被取消。结论与收尾必须照常落盘，否则照样停在 verifying —— 与上面 turnErr 分支
	// 同理，这里也换脱离取消的 ctx 写回（只影响落盘，不影响回合本身）。
	settleCtx, cancelSettle := completionVerifierFallbackContext(ctx)
	defer cancelSettle()
	// 结算这一轮必须带上已有的补做次数：upsert 写 repairs_used=excluded.repairs_used，
	// 漏掉字段就是把预算清零。于是 completionRepairsMaxFor 在复核路径上几乎
	// 不可达，completion_blocked 每轮都照发（本机 live 库 blocked 行的
	// repairs_used 只有 0/1/2，没有 3）。
	settled, _, repairsErr := store.GetTaskCompletion(settleCtx, task.ID)
	if repairsErr != nil {
		return repairsErr
	}
	if err := store.UpsertTaskCompletion(settleCtx, TaskCompletion{
		TaskID:          task.ID,
		RunID:           runIDOf(run),
		Status:          CompletionStatusVerifying,
		ReportJSON:      completionReportJSON(report),
		VerifierKey:     key,
		VerifierVerdict: verdict,
		DecisionID:      decision.ID,
		RepairsUsed:     settled.RepairsUsed,
		UpdatedAt:       time.Now().UTC(),
	}); err != nil {
		return err
	}
	return s.applyVerifierVerdict(settleCtx, store, task, run, report, decision, summary, verdict, findings, parseErr == nil)
}

// applyVerifierVerdict 把结论变成事实：pass 收尾，fail/uncertain 按未完成处理。
//
// 复核是后台回合，可能跑上一分钟：结论回来时任务可能已被用户取消、被重开、
// 或已经起了新一轮执行。那时结论不再描述任何现存的执行，只能留痕、不能改状态。
func (s *Service) applyVerifierVerdict(ctx context.Context, store *TaskStore, task Task, run *WorkflowRun, report CompletionReport, decision RouterDecision, summary, verdict string, findings []string, trusted bool) error {
	if reason, err := s.completionVerifierStaleReason(ctx, store, task, run); err != nil {
		return err
	} else if reason != "" {
		s.markVerifierVerdictStale(ctx, store, task, decision, reason)
		return nil
	}
	switch verdict {
	case CompletionVerdictPass:
		// 等复核的验收项以这条结论为准（W1 T3）：复核说做完了，它们就算达成。
		return s.commitCompletion(ctx, store, task, run, markAcceptanceVerified(report), verifierSummary(summary, findings), decision.ID)
	case CompletionVerdictUncertain:
		// 复核正常返回「无法判定」，且报告里没有任何可定位的证据缺口：继续
		// 阻塞只会写出「还有 0 项完成条件不成立」（#159）。放行收尾，但把
		// contract_unknown 留痕，事后仍可审计。
		//
		// 读不懂的输出（trusted=false）不走这条路：那可能是复核没跑对，
		// 不能当成「没有缺口」。
		gaps := completionGapLines(report)
		if trusted && len(findings) == 0 && len(gaps) == 0 {
			s.noteCompletionSystemRow(ctx, store, task, "completion-verifier-unknown:"+decision.ID,
				"独立复核无法判定，但没有可定位的证据缺口；按完成收尾（contract_unknown）。",
				decision.ID, ActivitySeverityWarning, ActivityClassDiagnostic)
			return s.commitCompletion(ctx, store, task, run, report, verifierSummary(summary, findings), decision.ID)
		}
		return s.blockVerifierVerdict(ctx, store, task, run, report, decision, "无法判定", findings)
	case CompletionVerdictFail:
		return s.blockVerifierVerdict(ctx, store, task, run, report, decision, "未完成", findings)
	default:
		return fmt.Errorf("复核结论 %q 不认识", verdict)
	}
}

func (s *Service) blockVerifierVerdict(ctx context.Context, store *TaskStore, task Task, run *WorkflowRun, report CompletionReport, decision RouterDecision, label string, findings []string) error {
	body := verifierVerdictDetail(label, findings)
	s.noteCompletionSystemRow(ctx, store, task, "completion-verifier:"+decision.ID, body, decision.ID, ActivitySeverityWarning, ActivityClassDiagnostic)
	// 复核说没做完：任务不能继续显示「进行中」。停在 waiting_user 让人看得见，
	// Router 仍可以在这个状态上继续补做（waiting_user 不算活动执行）。
	s.parkForUser(ctx, store, task)
	// 验收项文案必须跟着结论走。否则用户看到的还是「等待独立复核结论」，
	// 而复核其实已经判了 fail —— 同一句话既像还在处理、又像永久卡死。
	report = markAcceptanceVerdict(report, body)
	return s.blockCompletion(ctx, store, task, run, report, decision)
}

// completionVerifierStaleReason 判断复核结论回来时这一轮执行还在不在。
// 返回空串表示仍然有效。
func (s *Service) completionVerifierStaleReason(ctx context.Context, store *TaskStore, task Task, run *WorkflowRun) (string, error) {
	fresh, err := store.GetTask(ctx, task.ID)
	if err != nil {
		return "", err
	}
	switch fresh.Status {
	case StatusSuccess, StatusFail, StatusCancelled:
		return "任务已经结束（" + fresh.Status + "）", nil
	}
	if run == nil {
		return "", nil
	}
	current, hasCurrent, err := s.workflowRunForTask(ctx, store, task.ID)
	if err != nil {
		return "", err
	}
	if !hasCurrent || current == nil || current.ID != run.ID {
		return "任务已经起了新一轮执行", nil
	}
	return "", nil
}

// markVerifierVerdictStale 留一条可核对的说明，并把停在 verifying 的记录收成
// blocked —— 结论没被采用，不能让记录永远显示「复核中」。
func (s *Service) markVerifierVerdictStale(ctx context.Context, store *TaskStore, task Task, decision RouterDecision, reason string) {
	if existing, found, err := store.GetTaskCompletion(ctx, task.ID); err != nil {
		log.Printf("[completion-verifier] task=%s stale read: %v", task.ID, err)
	} else if found && existing.Status == CompletionStatusVerifying {
		existing.Status = CompletionStatusBlocked
		existing.UpdatedAt = time.Now().UTC()
		if err := store.UpsertTaskCompletion(ctx, existing); err != nil {
			log.Printf("[completion-verifier] task=%s stale settle: %v", task.ID, err)
		}
	}
	s.noteCompletionSystemRow(ctx, store, task, "completion-verifier-stale:"+decision.ID,
		"独立复核结论回来时"+reason+"，结论未采用：这一轮是否做完由当前执行自己判定。",
		decision.ID, ActivitySeverityInfo, ActivityClassDiagnostic)
}

// parkForUser 把非终态任务放回 waiting_user；终态（含已收尾）不动。
func (s *Service) parkForUser(ctx context.Context, store *TaskStore, task Task) {
	switch task.Status {
	case StatusSuccess, StatusFail, StatusCancelled:
		return
	}
	if err := store.UpdateTaskStatus(ctx, task.ID, StatusWaitingUser, false); err != nil {
		log.Printf("[completion-verifier] task=%s park status: %v", task.ID, err)
	}
}

// runCompletionVerifierTurn 起一个只读会话跑一轮复核，返回模型的原始输出。
func (s *Service) runCompletionVerifierTurn(ctx context.Context, store *TaskStore, task Task, run *WorkflowRun, report CompletionReport, summary, key string) (string, error) {
	config := s.RouterConfig()
	agentName := strings.TrimSpace(config.Agent)
	if agentName == "" {
		agentName = "claude"
	}
	if !strings.EqualFold(agentName, "claude") {
		return "", fmt.Errorf("复核只支持 Claude（当前 %s）", agentName)
	}
	agent := s.routerAgent
	if agent == nil {
		return "", errors.New("没有可用的 Claude 复核回合")
	}
	workspace, err := s.completionVerifierWorkspace(task)
	if err != nil {
		return "", err
	}
	res, err := agent.RunRouterTurn(ctx, RouterAgentRequest{
		RootID:                task.RootID,
		TaskID:                task.ID,
		SessionKey:            key,
		Cwd:                   workspace,
		ReadOnly:              true,
		Agent:                 agentName,
		Model:                 config.Model,
		Effort:                config.Effort,
		Prompt:                completionVerifierPrompt(task, run, report, summary, latestUserMessageBody(ctx, store, task.ID)),
		DeveloperInstructions: completionVerifierInstructions,
		// 空闲判据：只有连续这么久没有任何事件才算卡住。总上限由外层 ctx 管。
		Timeout: completionVerifierIdleTimeout,
	})
	if err != nil {
		return "", err
	}
	return res.FinalText, nil
}

// completionVerifierFallbackContext 给「回合已经失败」之后的收尾动作一个不受
// 原 ctx 取消影响的短期 ctx。复核失败十有八九就发生在 ctx 超时/取消之后，
// 沿用原 ctx 会让系统行、park、block 三件事一起静默失败。
func completionVerifierFallbackContext(ctx context.Context) (context.Context, context.CancelFunc) {
	base := context.Background()
	if ctx != nil {
		base = context.WithoutCancel(ctx)
	}
	return context.WithTimeout(base, completionVerifierFallbackTimeout)
}

// closeAbandonedVerifierRuntime 关掉被放弃的复核会话运行时。
//
// SendMessage 在 ctx 超时/取消后返回，但底层 CLI 进程未必跟着退出（2026-11-25
// 现场它又跑了近 4 分钟、烧掉一轮 token 才输出结论，而那时已经没人读了）。
// 关闭失败只记日志：它不影响收尾写库。
func (s *Service) closeAbandonedVerifierRuntime(ctx context.Context, task Task, key string) {
	if s == nil || s.routerAgent == nil || strings.TrimSpace(key) == "" {
		return
	}
	closeCtx, cancel := completionVerifierFallbackContext(ctx)
	defer cancel()
	if err := s.routerAgent.CloseRouterSession(closeCtx, task.RootID, key); err != nil {
		log.Printf("[completion-verifier] task=%s close runtime session=%s: %v", task.ID, key, err)
		return
	}
	log.Printf("[completion-verifier] task=%s closed abandoned runtime session=%s", task.ID, key)
}

// completionVerifierWorkspace 给复核选一个能看见产出的目录：优先任务 worktree，
// 树已被拆掉时回落项目根。
func (s *Service) completionVerifierWorkspace(task Task) (string, error) {
	if p := strings.TrimSpace(task.WorktreePath); p != "" && worktreeDirUsable(p) {
		return p, nil
	}
	if s.Roots == nil {
		return "", errors.New("找不到任务工作区（root provider 未配置）")
	}
	root, err := s.Roots.GetRoot(task.RootID)
	if err != nil {
		return "", err
	}
	p := strings.TrimSpace(root.RootPath)
	if p == "" || !worktreeDirUsable(p) {
		return "", fmt.Errorf("项目根目录不可用（%q）", p)
	}
	return p, nil
}

func (s *Service) locateCompletionTask(ctx context.Context, taskID string) (*TaskStore, Task, error) {
	if s == nil || s.Roots == nil {
		return nil, Task{}, errors.New("task roots not configured")
	}
	for _, root := range s.Roots.ListRoots() {
		store, err := s.taskStore(root.ID)
		if err != nil {
			continue
		}
		task, err := store.GetTask(ctx, taskID)
		if err == nil {
			return store, task, nil
		}
	}
	return nil, Task{}, fmt.Errorf("任务不存在: %s", taskID)
}

// loadCompletionDecision 读回触发这次收尾的决策；读不到时合成一个最小决策，
// 让复核仍能把结论落成事实（summary 为空，其余字段够用）。
func (s *Service) loadCompletionDecision(ctx context.Context, store *TaskStore, task Task, decisionID string) (RouterDecision, error) {
	decisionID = strings.TrimSpace(decisionID)
	if decision, err := NewRouterStore(store.db).GetDecision(ctx, decisionID); err == nil && decision != nil {
		return *decision, nil
	}
	return RouterDecision{ID: decisionID, TaskID: task.ID, RootID: task.RootID, TriggerKind: RouterTriggerUserMessage}, nil
}

func (s *Service) completionRunByID(ctx context.Context, store *TaskStore, runID string) (*WorkflowRun, error) {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return nil, nil
	}
	run, err := store.WorkflowRunByID(ctx, runID)
	if err != nil {
		return nil, err
	}
	return run, nil
}

func runIDOf(run *WorkflowRun) string {
	if run == nil {
		return ""
	}
	return run.ID
}

// completionClaimSummary 从决策里取回被驳回的那句完成声明（写进复核提示与收尾
// 摘要）。后台复核没有 action 参数，只能从决策存档里找。
func completionClaimSummary(decision RouterDecision) string {
	for _, action := range decision.Actions {
		if action.Kind == RouterActionComplete && strings.TrimSpace(action.Summary) != "" {
			return strings.TrimSpace(action.Summary)
		}
	}
	return ""
}
