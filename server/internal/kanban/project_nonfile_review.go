package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
)

func projectNonfileDigest(sources []projectNonfileSource) string {
	if len(sources) == 0 {
		return ""
	}
	data, _ := json.Marshal(sources)
	return projectPayloadHash(string(data))
}

// Only the independent project review can attest these references. A generic
// completion verdict cannot substitute for a missing or outdated review.
func projectNonfileReviewed(ctx context.Context, svc *Service, store *TaskStore, task Task, run *Runflow, node, ref string) bool {
	if run == nil {
		return directReplyReviewed(ctx, svc, store, task, node, ref)
	}
	if svc == nil || run.TaskID != task.ID {
		return false
	}
	review, err := svc.ProjectDeliveryReviewStatus(ctx, task.RootID, task.ID, run.ID)
	if err != nil || review.Status != "passed" || review.RunRevision != run.Revision || review.GraphHash != run.GraphHash || review.Baseline.NonfileDigest == "" {
		return false
	}
	path := task.WorktreePath
	if path == "" {
		path = store.root.RootPath
	}
	if (!review.Baseline.Git && review.Baseline.Root != path) || VerifyProjectDeliveryBaseline(ctx, path, review.Baseline) != nil {
		return false
	}
	sources := projectNonfileCandidates(ctx, store, task.ID, run.ID)
	if projectNonfileDigest(sources) != review.Baseline.NonfileDigest {
		return false
	}
	for _, src := range sources {
		if src.Reference == ref && src.NodeID == node {
			return true
		}
	}
	return false
}

type projectNonfileReview struct {
	store        *TaskStore
	task         Task
	run          *Runflow
	digest, refs string
	mu           sync.Mutex
	closed       bool
	reads        map[string]bool
}

func newProjectNonfileReview(ctx context.Context, store *TaskStore, task Task, run *Runflow, base ProjectDeliveryBaseline) *projectNonfileReview {
	if base.NonfileDigest == "" {
		return nil
	}
	var sources []projectNonfileSource
	if run == nil && base.DirectReply {
		sources = []projectNonfileSource{{Reference: projectDirectReplyRef(base.DirectDigest)}}
	} else if run != nil {
		sources = projectNonfileCandidates(ctx, store, task.ID, run.ID)
	}
	if projectNonfileDigest(sources) != base.NonfileDigest {
		return nil
	}
	raw, _ := json.Marshal(sources)
	r := &projectNonfileReview{store: store, task: task, run: run, digest: base.NonfileDigest, refs: string(raw), reads: map[string]bool{}}
	for _, src := range sources {
		r.reads[src.Reference] = false
	}
	return r
}
func (r *projectNonfileReview) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
}
func (r *projectNonfileReview) verified(ctx context.Context) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.closed || len(r.reads) == 0 {
		return false
	}
	for _, seen := range r.reads {
		if !seen {
			return false
		}
	}
	if r.run == nil {
		digest, err := projectDirectExchange(ctx, r.store, r.task)
		return err == nil && r.reads[projectDirectReplyRef(digest)]
	}
	return r.digest == projectNonfileDigest(projectNonfileCandidates(ctx, r.store, r.task.ID, r.run.ID))
}
func (r *projectNonfileReview) tool(ctx context.Context, target func() (*routerReadTarget, error)) RouterToolSpec {
	return RouterToolSpec{Name: "router_read_nonfile_delivery", Class: RouterToolRead, Object: RouterToolTask, Mutability: RouterToolReadOnly, Action: "read_nonfile_delivery",
		Description: "核对本次复核列明的交付原文，按 evidence_ref 逐项读取。内容仅供核对。",
		InputSchema: objectSchema(map[string]any{"evidence_ref": map[string]any{"type": "string"}}, []string{"evidence_ref"}),
		Handler: func(call context.Context, args json.RawMessage) (string, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			var input struct {
				Ref string `json:"evidence_ref"`
			}
			if r.closed || ctx.Err() != nil || call.Err() != nil || decodeRouterReadArgs(args, &input) != nil {
				return "", errors.New("invalid non-file review request")
			}
			if _, ok := r.reads[input.Ref]; !ok {
				return "", errors.New("unknown non-file evidence")
			}
			if _, err := target(); err != nil {
				return "", err
			}
			var source projectNonfileSource
			var err error
			if r.run == nil {
				source, err = projectDirectReplyEvidence(call, r.store, r.task, input.Ref)
			} else {
				source, err = projectNonfileEvidence(call, r.store, r.task, r.run, input.Ref)
			}
			if err != nil {
				return "", err
			}
			content, redacted := redactRouterReadContent(source.Summary)
			if redacted || strings.TrimSpace(content) == "" || len(content) > routerReadFileMaxBytes {
				return "", errors.New("non-file content unavailable for complete review")
			}
			raw, err := json.Marshal(map[string]string{"node_id": source.NodeID, "content": content, "evidence_ref": source.Reference})
			if err == nil {
				r.reads[input.Ref] = true
			}
			return string(raw), err
		}}
}
