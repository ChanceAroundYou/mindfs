package mindfs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// Use the same evidence gate for display and submission. The projection must
// not settle an orphan or materialize task badges.
func checkProjectAcceptance(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow, kind string, a projectCloseoutArgs, review ProjectDeliveryReview) (string, bool, error) {
	// A later receipt cannot supersede an older review which is still
	// executing locally or durably running. Allow a hold to be recorded.
	if a.OwnerDecision == nil || a.OwnerDecision.Outcome == "complete" {
		if err := requireSettledReviews(ctx, store, task, run); err != nil {
			return "", false, err
		}
	}
	if run == nil {
		if a.OwnerDecision != nil {
			return "", false, ErrProjectActionSubmitInvalid
		}
		return checkMachineAcceptance(ctx, svc, store, task, run, kind, a, review)
	}
	prior, err := lastOwnerReceipt(ctx, store, task.ID, run.ID)
	if err != nil {
		return "", false, err
	}
	if prior.decision == nil && a.OwnerDecision == nil {
		return checkMachineAcceptance(ctx, svc, store, task, run, kind, a, review)
	}
	stamp, err := ownerAcceptance(ctx, svc, store, task, run, kind, a, prior, review)
	return stamp, false, err
}

func checkMachineAcceptance(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow, kind string, a projectCloseoutArgs, review ProjectDeliveryReview) (stamp string, register bool, err error) {
	fail := func(err error) (string, bool, error) { return "", false, err }
	direct := run == nil
	if !direct {
		stamp = fmt.Sprintf("%d", run.Revision)
	}
	// Older code tasks can deliver directly in the project root.
	// Bind acceptance and completion to the same reviewed Git commit.
	path, err := projectCloseoutWorkspace(ctx, svc, task)
	if err != nil {
		return fail(err)
	}
	var baseline ProjectDeliveryBaseline
	if !direct {
		baseline, err = captureProjectGitIdentity(ctx, path, false)
	}
	if err != nil {
		return fail(err)
	}
	routine := false
	if direct {
		if review.Status != "passed" || review.Baseline.DirectDigest == "" || verifyDirectReview(ctx, store, task, path, review.Baseline) != nil {
			return fail(errors.New("project closeout: current independent direct review required"))
		}
		stamp = review.ActionID + ":" + review.Baseline.DirectDigest
	} else if baseline.Git || review.Status != "not_requested" {
		// 分级收尾：常规文档交付可由负责人核实证据完成（服务端判定，不可自报
		// 降级，且真实变更范围必须全为文档）；其余交付与未决复核一律保持严格。
		// passed 的原复核结果照旧核验。stamp 绑定交付提交，提交变化即重新核实。
		if review.Status != "passed" {
			saved, err := store.ListAcceptanceItems(ctx, task.ID, a.RunID)
			if err != nil {
				return fail(err)
			}
			commit, ok, err := projectRoutineCloseoutAllowed(ctx, svc, store, task, run, review, a.Items, saved)
			if err != nil {
				return fail(err)
			}
			if ok {
				routine = true
				if commit != baseline.Commit {
					return fail(ErrProjectActionSubmitConflict)
				}
				inputs, err := projectReviewInputs(ctx, store, task, run)
				if err != nil {
					return fail(err)
				}
				stamp += ":tier-routine:" + commit + ":" + projectIntakeDigest([]string{inputs, run.GraphHash, review.ActionID})
				if kind == "complete_task" && len(saved) > 0 {
					var previous string
					err := store.db.QueryRowContext(ctx, `SELECT coalesce(json_extract(payload_json,'$.routine_stamp'),'') FROM task_events
 WHERE task_id=? AND type='project_effect' AND json_extract(payload_json,'$.run_id')=?
 AND json_extract(payload_json,'$.kind')='record_acceptance' ORDER BY rowid DESC LIMIT 1`, task.ID, a.RunID).Scan(&previous)
					if err != nil && !errors.Is(err, sql.ErrNoRows) {
						return fail(err)
					}
					if previous != "" && previous != stamp {
						return fail(errors.New("project delivery: registration changed; verify and register current evidence again"))
					}
				}
			}
		}
		if !routine {
			if review.Status != "passed" || review.RunRevision != run.Revision || review.GraphHash != run.GraphHash {
				return fail(fmt.Errorf("project closeout: independent review required for this run (status=%s, action=%s). Check project_inspect review before retry; ordinary delivery: inspect owner_evidence and submit owner_decision with verification", review.Status, review.ActionID))
			}
			if err := verifyProjectReviewInputs(ctx, store, task, run, review.Baseline); err != nil {
				return fail(err)
			}
			if err := VerifyProjectDeliveryBaseline(ctx, path, review.Baseline); err != nil {
				return fail(err)
			}
			stamp += ":" + review.ActionID + ":" + review.Baseline.Commit
		}
	}
	items := a.Items
	if kind == "complete_task" {
		saved, err := store.ListAcceptanceItems(ctx, task.ID, a.RunID)
		if err != nil {
			return fail(err)
		}
		if routine {
			items, err = projectRoutineCompletionItems(run, saved)
		} else {
			items, err = projectCompletionList(ctx, store, task, run, review, saved)
		}
		register = len(items) > len(saved)
		if err != nil {
			return fail(err)
		}
	}
	items, err = normalizeProjectCompletionItems(items)
	if err != nil {
		return fail(err)
	}
	// 常规分级没有已复核范围：每个产物必须来自正确工作树、在绑定提交中受控且
	// 内容一致；严格路径保留原始复核结果与读 receipt 绑定。
	if routine {
		if err := verifyProjectRoutineArtifactsCommitted(ctx, svc, store, task, run, items, baseline); err != nil {
			return fail(err)
		}
	} else {
		if err := verifyReviewedArtifacts(ctx, store, review, run, items); err != nil {
			return fail(err)
		}
	}
	if !projectCompletionScopeMatches(items, review.Baseline) {
		return fail(errors.New("project closeout: acceptance files differ from reviewed delivery files"))
	}
	if direct && !directAcceptanceMatches(items, review.Baseline) {
		return fail(errors.New("project closeout: artifacts differ from direct review"))
	}
	if err := validateProjectAcceptanceEvidence(ctx, svc, store, task, run, items); err != nil {
		return fail(err)
	}
	if kind == "complete_task" {
		hash, err := projectCompletionItemsHash(ctx, svc, store, task, run, items)
		if err != nil {
			return fail(err)
		}
		stamp += ":" + hash
		report, err := svc.EvaluateCompletion(ctx, store, task, run)
		if err != nil {
			return fail(err)
		}
		if !report.Passed {
			if gaps := completionGapLines(report); len(gaps) > 0 {
				detail, _ := redactRouterReadContent(strings.Join(gaps, "\n"))
				detail, _ = truncateRouterReadContent(detail, 2000)
				return fail(fmt.Errorf("project closeout: evidence gate: %s", detail))
			}
			return fail(errors.New("project closeout: evidence gate not passed"))
		}
	}
	return stamp, register, nil
}
