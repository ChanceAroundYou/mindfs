package kanban

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"
)

// 异步复核回合（Plan 2026-11-20 Task 7）。
//
// 证据门是硬证据：契约里写了的项，Go 求值说了算。但没有契约的任务（直连任务、
// 未声明完成证据的工作流）机检只能回答「对话收干净了吗」，回答不了「事情真的
// 做完了吗」。这一层补的是后者 —— 另起一个只读会话（Read/Grep/Glob），让它看
// 工作区给出 pass/fail/uncertain。
//
// 三条约束来自 spec §6.4.2：
//   - 复核不能占 Router 回合：apply 只落 verifying 就返回，判定在后台跑；
//   - 只走 Claude：ToolPolicy 只有 Claude 适配器能强制，别的 harness 上「只读」没有保证；
//   - 复核是模型判定，不是证明：结论落库并如实展示，不被当成机检证据。

const (
	// CompletionStatusVerifying 表示完成声明已受理、复核还没回来。
	CompletionStatusVerifying = "verifying"

	CompletionVerdictPass      = "pass"
	CompletionVerdictFail      = "fail"
	CompletionVerdictUncertain = "uncertain"

	// completionVerifierIdleTimeout 是「多久没有任何新事件」的预算，不是总时长。
	//
	// 2026-11-25 现场：复核在工作区里读了 73 次、跑了 5 分 43 秒并算出 pass，
	// 却被 120 秒硬超时拦腰砍断，结论没人收，界面只剩「正在独立复核」。复核要
	// 核对的是真实产物，耗时由任务规模决定；只有长时间毫无事件才说明卡住。
	completionVerifierIdleTimeout = 90 * time.Second

	// completionVerifierMaxRuntime 是单个复核回合的总上限（含持续有事件的
	// 情况）：再长的复核也不该无限占着 agent 池与 token。
	completionVerifierMaxRuntime = 10 * time.Minute

	// completionVerifierStaleAfter 是「没有采集者了」的判定线：看门狗与启动
	// 对账都按它区分「还在跑」与「早已无人收口」。
	completionVerifierStaleAfter = completionVerifierMaxRuntime + 2*time.Minute

	// completionVerifierStaleMinutes 是上面那条线的分钟数，只用于用户可见文案，
	// 避免把 12m0s 这种格式直接写进消息。
	completionVerifierStaleMinutes = int(completionVerifierStaleAfter / time.Minute)

	// completionVerifierFallbackTimeout 约束复核失败后的收尾写库/关会话：
	// 这些动作必须用脱离原 ctx 的 context，不能跟着已经超时的回合一起死。
	completionVerifierFallbackTimeout = 10 * time.Second

	// completionVerifierWatchdogInterval 是运行期看门狗的扫描间隔。
	completionVerifierWatchdogInterval = time.Minute

	completionVerifierSessionPrefix = "verify-"
	completionVerifierPromptLimit   = 2000
)

// reconcileVerifyingCompletions 把停在 verifying 的行收口成 blocked：复核是后台
// goroutine，进程一死就没人把结论写回来，不收拾的话任务会永远显示「复核中」。
//
// 进程重启只是最后一根稻草：如果这条记录在重启前就已经超过无人收口的时间线，
// 文案必须说「早已超时」而不是「被重启打断」——2026-11-25 现场就是这样，复核
// 120 秒就被砍断，27 分钟后重启却把原因写成了重启。
func (s *Service) reconcileVerifyingCompletions(ctx context.Context, store *TaskStore) {
	rows, err := store.ListVerifyingCompletions(ctx)
	if err != nil {
		log.Printf("[completion-verifier] list verifying: %v", err)
		return
	}
	now := time.Now().UTC()
	for _, row := range rows {
		task, err := store.GetTask(ctx, row.TaskID)
		if err != nil {
			log.Printf("[completion-verifier] reconcile task=%s read: %v", row.TaskID, err)
			continue
		}
		if completionVerificationAbandoned(row, now) {
			if err := s.settleVerifyingCompletion(ctx, store, task, row,
				"completion-verifier-timeout:"+row.TaskID,
				fmt.Sprintf("复核早已超时未收口（最后一次进展距今超过 %d 分钟），本次启动只是补做对账：这是系统故障，不是待你判断的完成状态；按未完成处理，请排查复核会话后重试。", completionVerifierStaleMinutes), ActivitySeverityWarning); err != nil {
				log.Printf("[completion-verifier] reconcile task=%s: %v", row.TaskID, err)
			}
			continue
		}
		if err := s.settleVerifyingCompletion(ctx, store, task, row,
			"completion-verifier-interrupted:"+row.TaskID,
			"复核被重启打断：这是系统故障，本轮没有复核结论；按未完成处理，请排查复核会话后重试。", ActivitySeverityWarning); err != nil {
			log.Printf("[completion-verifier] reconcile task=%s: %v", row.TaskID, err)
		}
	}
}

// completionVerificationAbandoned 报告一条 verifying 记录是否已经过了无人收口
// 的时间线。UpdatedAt 是复核开始（最近一次 status=verifying 写入）的时刻；零值
// 是历史数据，交给启动对账按「被重启打断」处理。
func completionVerificationAbandoned(row TaskCompletion, now time.Time) bool {
	if row.Status != CompletionStatusVerifying || row.UpdatedAt.IsZero() {
		return false
	}
	return now.Sub(row.UpdatedAt) > completionVerifierStaleAfter
}

// settleVerifyingCompletion 把一条 verifying 记录收成 blocked，并留一条可核对
// 的系统行。activityID 同时是去重身份：同一任务同一种原因只留一条。
func (s *Service) settleVerifyingCompletion(ctx context.Context, store *TaskStore, task Task, row TaskCompletion, activityID, body, severity string) error {
	if err := store.UpsertTaskCompletion(ctx, TaskCompletion{
		TaskID:          row.TaskID,
		RunID:           row.RunID,
		Status:          CompletionStatusBlocked,
		ReportJSON:      row.ReportJSON,
		VerifierKey:     row.VerifierKey,
		VerifierVerdict: row.VerifierVerdict,
		DecisionID:      row.DecisionID,
		RepairsUsed:     row.RepairsUsed,
		UpdatedAt:       time.Now().UTC(),
	}); err != nil {
		return err
	}
	s.noteCompletionSystemRow(ctx, store, task, activityID, body, row.DecisionID, severity, ActivityClassDiagnostic)
	return nil
}

// StartCompletionVerifierWatchdog 起运行期复核看门狗：启动时不扫（启动对账由
// RecoverOnStartupForRoot 负责），之后每分钟把「早已无人收口」的 verifying 行
// 收成 blocked。没有它的话，复核 goroutine 一旦异常退出（panic 被 recover 后
// 只剩一行日志），界面会一直停在「正在独立复核」，直到下一次进程重启。
func (s *Service) StartCompletionVerifierWatchdog(ctx context.Context) {
	if s == nil {
		return
	}
	s.verifierWatchOnce.Do(func() {
		go func() {
			ticker := time.NewTicker(completionVerifierWatchdogInterval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					s.SweepStaleCompletionVerifications(ctx)
				}
			}
		}()
	})
}

// SweepStaleCompletionVerifications 扫一遍所有 root 的超时 verifying 行，返回
// 本轮收口的条数。单个 root 失败只记日志，不影响其它 root。
func (s *Service) SweepStaleCompletionVerifications(ctx context.Context) int {
	if s == nil || s.Roots == nil {
		return 0
	}
	now := time.Now().UTC()
	total := 0
	for _, root := range s.Roots.ListRoots() {
		store, err := s.taskStore(root.ID)
		if err != nil {
			log.Printf("[completion-verifier] watchdog root=%s store: %v", root.ID, err)
			continue
		}
		rows, err := store.ListVerifyingCompletions(ctx)
		if err != nil {
			log.Printf("[completion-verifier] watchdog root=%s list: %v", root.ID, err)
			continue
		}
		for _, row := range rows {
			if !completionVerificationAbandoned(row, now) {
				continue
			}
			task, err := store.GetTask(ctx, row.TaskID)
			if err != nil {
				log.Printf("[completion-verifier] watchdog task=%s read: %v", row.TaskID, err)
				continue
			}
			run, runErr := s.completionRunByID(ctx, store, row.RunID)
			if runErr != nil {
				run = nil
			}
			reason, err := s.completionVerifierStaleReason(ctx, store, task, run)
			if err != nil {
				log.Printf("[completion-verifier] watchdog task=%s stale check: %v", row.TaskID, err)
				continue
			}
			if reason != "" {
				// 任务已结束或已起新一轮执行：结论本来也不会被采用，只归档，
				// 绝不能把正在跑的新一轮打成 waiting_user。
				if err := s.settleVerifyingCompletion(ctx, store, task, row,
					"completion-verifier-stale:"+row.TaskID,
					"独立复核结论未采用："+reason+"。这条复核记录只做归档。", ActivitySeverityInfo); err != nil {
					log.Printf("[completion-verifier] watchdog task=%s stale settle: %v", row.TaskID, err)
					continue
				}
				total++
				continue
			}
			if err := s.settleVerifyingCompletion(ctx, store, task, row,
				"completion-verifier-timeout:"+row.TaskID,
				fmt.Sprintf("复核长时间没有结论（超过 %d 分钟没有收口）：这是系统故障；按未完成处理，请排查复核会话后重试。", completionVerifierStaleMinutes), ActivitySeverityWarning); err != nil {
				log.Printf("[completion-verifier] watchdog task=%s timeout settle: %v", row.TaskID, err)
				continue
			}
			s.parkForUser(ctx, store, task)
			total++
		}
	}
	if total > 0 {
		kanbanLogDebugf("[completion-verifier] watchdog settled=%d", total)
	}
	return total
}

// noteCompletionSystemRow 落一条确定性的完成系统通知：同一条决策重放不会多出
// 一条（AddEventOnce 按事件 ID 去重）。
//
// G-WTQ 退役：通知不再写 task_activities 活动行 —— 结构化真值是 task_events
// （notice_id 保留原确定性 ID，severity/class 随载荷留档），看板刷新走
// task.updated。旧库里的历史活动行只读兼容，不在这里续写。
func (s *Service) noteCompletionSystemRow(ctx context.Context, store *TaskStore, task Task, id, body, decisionID, severity, class string) {
	created, err := store.AddEventOnce(ctx, TaskEvent{
		ID:        id,
		TaskID:    task.ID,
		Type:      TaskEventCompletionNotice,
		Payload:   eventPayload(map[string]any{"notice_id": id, "body": body, "decision_id": decisionID, "severity": severity, "class": class}),
		CreatedAt: time.Now().UTC(),
	})
	if err != nil {
		// 这条写入失败以前是完全静默的：复核在超时 ctx 上写「不可用」通知，
		// SQL 拿到 context canceled 后什么都没留下，日志里也查不到原因。
		log.Printf("[completion-verifier] note event id=%s task=%s: %v", id, task.ID, err)
		return
	}
	if !created {
		return
	}
	s.NotifyTaskCardChanged(ctx, task.RootID, task.ID)
}

func verifierSummary(summary string, findings []string) string {
	summary = strings.TrimSpace(summary)
	note := "完成：独立复核回合核对工作区后判定已完成"
	if len(findings) > 0 {
		note += "（" + strings.Join(findings, "；") + "）"
	}
	if summary == "" {
		return note
	}
	return summary + "\n" + note
}

const completionVerifierInstructions = `你是一个独立的完成度复核者。你只能读，不能改：可用工具只有 Read、Grep、Glob。
你看不到对话，只能看到下面这份任务说明、被驳回的完成声明与缺口清单，以及当前工作区里的文件。
请以工作区里能核对到的实际内容为准，不要相信声明里自称完成的部分。`

// latestUserMessageBody 取该任务最后一条用户留言：复核判断「做没做到」只能靠
// 任务名与这句要求，不是靠任务名。
//
// 新运行时的真值是 router_decisions 触发载荷（留言不落 task_activities）；
// 查不到才回落旧库的活动行 —— 那条路径只服务历史数据。
func latestUserMessageBody(ctx context.Context, store *TaskStore, taskID string) string {
	if record, ok := latestRouterUserMessage(ctx, store.db, taskID); ok {
		return record.Body
	}
	// 兼容旧库（只读）：旧任务的用户留言仍在 task_activities。
	items, err := NewActivityStore(store.db).ListIncludingHidden(ctx, taskID)
	if err != nil {
		return ""
	}
	for i := len(items) - 1; i >= 0; i-- {
		item := items[i]
		if item == nil || item.Role != RoleUser || strings.TrimSpace(item.Body) == "" {
			continue
		}
		return item.Body
	}
	return ""
}

// completionVerifierPrompt 把任务、声明与缺口摊给复核者。
func completionVerifierPrompt(task Task, run *Runflow, report CompletionReport, summary, goal string) string {
	var b strings.Builder
	b.WriteString("请判断这个任务是否真的做完了。\n\n")
	fmt.Fprintf(&b, "任务：%s\n", strings.TrimSpace(task.Name))
	if goal != "" {
		fmt.Fprintf(&b, "用户要求：%s\n", truncateRouterText(goal, completionVerifierPromptLimit))
	}
	if summary != "" {
		fmt.Fprintf(&b, "被驳回的完成声明：%s\n", truncateRouterText(summary, completionVerifierPromptLimit))
	}
	if len(report.Items) > 0 {
		b.WriteString("\n机检没能确认的项：\n")
		for _, line := range completionGapLines(report) {
			fmt.Fprintf(&b, "- %s\n", line)
		}
	}
	b.WriteString("\n请在工作区里核实这些产出是否真的存在、是否与任务要求一致，然后只输出一个 JSON 对象：\n")
	b.WriteString(`{"verdict":"pass|fail|uncertain","findings":["核对到的具体证据或缺失"],"missing":["还缺什么"]}` + "\n")
	b.WriteString("pass 只在你能指出具体证据时使用；看不到证据、或证据与要求对不上时用 fail；无法判断时用 uncertain。")
	return b.String()
}
