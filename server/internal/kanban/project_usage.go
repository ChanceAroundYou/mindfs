package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"sync/atomic"
	"time"

	"mindfs/server/internal/agent/types"
)

type projectTurnUsage struct {
	Turn         string          `json:"turn_id"`
	Request      RouterSelection `json:"request"`
	Elapsed      int64           `json:"elapsed_ms"`
	Calls        int64           `json:"tool_calls"`
	Status       string          `json:"status"`
	Input        *int            `json:"input_tokens"`
	Output       *int            `json:"output_tokens"`
	Cached       *int            `json:"cache_read_tokens"`
	Written      *int            `json:"cache_write_tokens"`
	Finished     time.Time       `json:"finished_at"`
	Background   bool            `json:"background,omitempty"`
	Requests     *int64          `json:"provider_requests,omitempty"`
	FirstEventMS *int64          `json:"first_provider_event_ms,omitempty"`
	ToolMS       *int64          `json:"tool_time_ms,omitempty"`
}

// Each invocation counts separately, including a failed attempt of the same turn.
// Keep only metadata, never prompts, response text, paths or tool arguments.
func projectMeterTools(tools []RouterToolSpec, metrics *types.ProjectMetrics) ([]RouterToolSpec, *atomic.Int64) {
	calls := new(atomic.Int64)
	out := append([]RouterToolSpec(nil), tools...)
	for i, s := range out {
		if s.Handler == nil {
			continue
		}
		out[i].Handler = func(ctx context.Context, b json.RawMessage) (string, error) {
			calls.Add(1)
			defer metrics.RecordTool(time.Now())
			return s.Handler(ctx, b)
		}
	}
	return out, calls
}
func projectUsageSchema(ctx context.Context, store *TaskStore) error {
	_, err := store.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS project_turn_usage(
 seq INTEGER PRIMARY KEY, root_id TEXT NOT NULL,project_id TEXT NOT NULL,root_instance TEXT NOT NULL,
 revision INTEGER NOT NULL,owner_id TEXT NOT NULL,context_key TEXT NOT NULL,usage_json TEXT NOT NULL)`)
	return err
}
func recordProjectUsage(ctx context.Context, store *TaskStore, t *ProjectContextTurn, cfg RouterConfig, meta RouterTurnMeta, status string, start time.Time, calls int64) {
	row := projectTurnUsage{Turn: t.TurnID, Request: RouterSelection{Agent: cfg.Agent, Model: cfg.Model, Effort: cfg.Effort}, Status: status, Elapsed: time.Since(start).Milliseconds(), Calls: calls, Finished: time.Now().UTC()}
	row.Background = t.background
	if m := t.metrics; m != nil {
		spent := m.ToolTotal().Milliseconds()
		row.ToolMS = &spent
		if n := m.Requests(); n > 0 {
			row.Requests = &n
		}
		if d := m.FirstEvent(); d > 0 {
			ms := d.Milliseconds()
			row.FirstEventMS = &ms
		}
	}
	if meta.UsageReported || meta.PromptTokens > 0 || meta.CompletionTokens > 0 {
		row.Input, row.Output, row.Cached, row.Written = &meta.PromptTokens, &meta.CompletionTokens, meta.CacheReadTokens, meta.CacheWriteTokens
	}
	raw, err := json.Marshal(row)
	if err == nil {
		err = projectUsageSchema(ctx, store)
	}
	if err == nil {
		_, err = store.db.ExecContext(ctx, `INSERT INTO project_turn_usage(root_id,project_id,root_instance,revision,owner_id,context_key,usage_json) VALUES(?,?,?,?,?,?,?)`, t.RootID, t.ProjectID, t.Ref.RootInstance, t.Ref.Revision, t.OwnerID, t.ContextKey, string(raw))
	}
	if err != nil {
		log.Printf("[router] usage unavailable turn=%s err=%v", t.TurnID, err)
	}
}
func projectTurnEvidence(ctx context.Context, t *ProjectContextTurn, store *TaskStore, view, task string, offset int, out map[string]any) (string, error) {
	svc := t.holder.service
	if offset != 0 && (view != "usage" || task != "") {
		return "", errors.New("INVALID_OFFSET")
	}
	if view == "config" {
		if task != "" {
			return "", errors.New("CONFIG_IS_PROJECT_SCOPED")
		}
		cfg := svc.ProjectRouterConfig(t.Ref).Normalized()
		out["configured"] = RouterSelection{Agent: cfg.Agent, Model: cfg.Model, Effort: cfg.Effort}
		out["provider_model_state"] = "not_reported"
		return marshalRouterToolJSON(out)
	}
	if task != "" {
		card, err := store.GetTask(ctx, task)
		if err != nil || card.RootID != t.RootID {
			return "", ErrRouterReadCrossProject
		}
		run, ok, err := svc.runflowForTask(ctx, store, task)
		if err != nil {
			return "", errors.New("RUN_UNAVAILABLE")
		}
		if !ok || run == nil || run.TaskID != task {
			out["state"] = "no_current_run"
			if view != "review" || run != nil || ok {
				return marshalRouterToolJSON(out)
			}
			if _, err := projectDirectExchange(ctx, store, card); err != nil {
				return marshalRouterToolJSON(out)
			}
			out["state"] = "direct_conversation"
		} else {
			out["run_id"] = run.ID
		}
		if view == "review" {
			review, err := svc.ProjectDeliveryReviewStatus(ctx, t.RootID, task, runIDOf(run))
			if err != nil {
				return "", errors.New("REVIEW_UNAVAILABLE")
			}
			recovery, gap := svc.acceptanceRecovery(ctx, store, card, run, review)
			if recovery.State != "" {
				out["recovery"] = recovery
				out["completion_ready"] = recovery.ready()
				if !recovery.ready() {
					detail := recovery.State
					if gap != nil {
						detail, _ = redactRouterReadContent(gap.Error())
					}
					out["completion_gap"], _ = truncateRouterReadContent(detail, 2000)
				}
			}
			if review.ActionID != "" {
				var missing string
				if err := store.db.QueryRowContext(ctx, `SELECT missing_json FROM project_review_evidence_missing WHERE action_id=? AND task_id=? AND run_id=?`, review.ActionID, task, runIDOf(run)).Scan(&missing); err == nil {
					var items []string
					if json.Unmarshal([]byte(missing), &items) == nil && len(items) > 0 {
						for i := range items {
							items[i], _ = redactRouterReadContent(items[i])
							items[i], _ = truncateRouterReadContent(items[i], 1000)
						}
						out["evidence_missing"] = items
						source := projectRepairSource{Kind: "review_missing", ID: review.ActionID}
						if run != nil && projectReviewMissingAvailable(ctx, svc, store, card, run, source) {
							out["repair_source"] = source
						}
					}
				}
			}
			if run != nil && review.ActionID != "" {
				source := projectRepairSource{Kind: "review_defect", ID: review.ActionID}
				if projectReviewDefectAvailable(ctx, svc, store, card, run, source) {
					out["repair_source"] = source
				}
			}
			var verdictJSON string
			if review.ActionID != "" && store.db.QueryRowContext(ctx, `SELECT verdict_json FROM project_review_verdicts WHERE action_id=?`, review.ActionID).Scan(&verdictJSON) == nil {
				var verdict struct {
					Verdict string `json:"verdict"`
				}
				if json.Unmarshal([]byte(verdictJSON), &verdict) == nil {
					out["verdict"] = verdict.Verdict
				}
			}
			review.Baseline.Root = ""
			review.Error, _ = redactRouterReadContent(review.Error)
			for i, text := range review.Findings {
				clean, _ := redactRouterReadContent(text)
				review.Findings[i], _ = truncateRouterReadContent(clean, 2000)
			}
			if review.Baseline.DirectReply && review.Status == "passed" && directReplyReviewed(ctx, svc, store, card, "", projectDirectReplyRef(review.Baseline.DirectDigest)) {
				out["evidence_ref"] = projectDirectReplyRef(review.Baseline.DirectDigest)
			}
			out["review"] = review
		} else {
			out["source"] = "worker_session_fold_samples"
			out["coverage"] = "partial"
			out["cost"] = nil
			if usage, ok := svc.completionUsage(ctx, card, run); ok {
				out["usage"] = usage
			} else {
				out["state"] = "unavailable"
			}
		}
		return marshalRouterToolJSON(out)
	}
	if view == "review" {
		return "", errors.New("TASK_REQUIRED")
	}
	if err := projectUsageSchema(ctx, store); err != nil {
		return "", errors.New("USAGE_UNAVAILABLE")
	}
	rows, err := store.db.QueryContext(ctx, `SELECT usage_json FROM project_turn_usage WHERE root_id=? AND project_id=? AND root_instance=? AND revision=? AND owner_id=? AND context_key=? ORDER BY seq DESC LIMIT 21 OFFSET ?`, t.RootID, t.ProjectID, t.Ref.RootInstance, t.Ref.Revision, t.OwnerID, t.ContextKey, offset)
	if err != nil {
		return "", errors.New("USAGE_UNAVAILABLE")
	}
	defer rows.Close()
	list := []projectTurnUsage{}
	for rows.Next() {
		if len(list) == 20 {
			out["next_offset"] = offset + 20
			break
		}
		var raw string
		var row projectTurnUsage
		if rows.Scan(&raw) != nil || json.Unmarshal([]byte(raw), &row) != nil {
			return "", errors.New("USAGE_UNAVAILABLE")
		}
		list = append(list, row)
	}
	if rows.Err() != nil {
		return "", errors.New("USAGE_UNAVAILABLE")
	}
	out["items"], out["source"], out["cost"] = list, "project_router_turns", nil
	out["provider_model_state"] = "not_reported"
	return marshalRouterToolJSON(out)
}
