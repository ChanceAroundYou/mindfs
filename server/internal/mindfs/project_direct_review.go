package mindfs

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// A missing workflow binding alone is not proof of a direct conversation.
// Require a settled historical exchange and reject orphaned/migrating runs.
func projectDirectExchange(ctx context.Context, store *TaskStore, task Task) (string, error) {
	invalid := errors.New("project review: missing or superseded direct conversation")
	engine, err := store.TaskEngine(ctx, task.ID)
	if err != nil || engine.Engine != EngineConversation || engine.RunflowID != "" || task.RootID != store.root.ID {
		return "", invalid
	}
	var exists bool
	if err = store.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM runflows WHERE task_id=?)", task.ID).Scan(&exists); err != nil || exists {
		return "", invalid
	}
	history, err := NewActivityStore(store.db).List(ctx, task.ID)
	if err != nil {
		return "", err
	}
	var user, reply TaskActivity
	for _, row := range history {
		if row.Hidden {
			continue
		}
		switch row.Type {
		case ActivityTypeUserMessage:
			user = *row
			reply = TaskActivity{}
		case ActivityTypeAgentReply:
			reply = *row
		}
	}
	if user.ID == "" || reply.ID == "" || reply.Status != ActivityStatusCompleted || strings.TrimSpace(user.Body) == "" || strings.TrimSpace(reply.Body) == "" || user.RunID != "" || reply.RunID != "" || user.RunflowNodeID != "" || reply.RunflowNodeID != "" || reply.ReplyToID != "" && reply.ReplyToID != user.ID {
		return "", invalid
	}
	if task.CreateWorktree && task.WorktreePath == "" || task.WorktreeMissing {
		return "", invalid
	}
	messages, err := listRouterUserMessages(ctx, store.db, task.ID)
	if err != nil {
		return "", err
	}
	if len(messages) > 0 {
		latest := messages[len(messages)-1]
		if latest.ID != user.ID && (latest.At.IsZero() || !latest.At.Before(user.CreatedAt)) {
			return "", invalid
		}
	}
	return projectIntakeDigest([]any{task.ID, task.RootID, task.Name, task.WorktreePath, task.WorktreeRootID, task.CreateWorktree, user, reply}), nil
}

func directReviewScope(kind string) bool {
	switch kind {
	case "review", "record_acceptance", "complete_task", "archive_task":
		return true
	}
	return false
}

func directReviewFiles(list string) []string {
	var files []string
	if json.Unmarshal([]byte(list), &files) != nil {
		return nil
	}
	return files
}

// Hash full files through the same bound descriptors used by router_read_file.
// An ignored file or a non-Git delivery can change without changing HEAD.
func bindDirectReview(ctx context.Context, store *TaskStore, task Task, path string, files []string, base ProjectDeliveryBaseline) (ProjectDeliveryBaseline, error) {
	invalid := errors.New("project review: direct delivery requires distinct relative file paths")
	if len(files) > 32 || (len(files) == 0) != base.DirectReply || base.NonfileDigest != "" && !base.DirectReply {
		return base, invalid
	}
	exchange, err := projectDirectExchange(ctx, store, task)
	if err != nil {
		return base, err
	}
	target, err := resolveRouterReadRoot(&RouterReadBoundary{}, RouterReadAuthorization{RootID: task.RootID, TaskID: task.ID, RootPath: path})
	if err != nil {
		return base, err
	}
	hashes := map[string]string{}
	for _, name := range files {
		if err := ctx.Err(); err != nil {
			return base, err
		}
		if name == "" || len(name) > 1024 || hashes[name] != "" {
			return base, invalid
		}
		resolved, err := target.resolvePath(name, routerReadResolveOptions{requireRegular: true})
		if err != nil || resolved.Rel != name {
			return base, invalid
		}
		f, stat, err := openRouterReadBoundFile(resolved)
		if err != nil {
			return base, err
		}
		hash := sha256.New()
		n, err := io.Copy(hash, f)
		f.Close()
		if err != nil || n == 0 || n != stat.Size() {
			return base, invalid
		}
		hashes[name] = fmt.Sprintf("%x", hash.Sum(nil))
	}
	raw, err := json.Marshal(files)
	if err != nil {
		return base, err
	}
	if !base.Git {
		base.Root = path
	}
	if base.DirectReply {
		base.DirectDigest = exchange
		base.NonfileDigest = projectNonfileDigest([]projectNonfileSource{{Reference: projectDirectReplyRef(exchange)}})
		return base, nil
	}
	base.DirectFiles = string(raw)
	base.DirectDigest = projectIntakeDigest([]any{exchange, hashes})
	return base, nil
}

func verifyDirectReview(ctx context.Context, store *TaskStore, task Task, path string, base ProjectDeliveryBaseline) error {
	current, err := bindDirectReview(ctx, store, task, path, directReviewFiles(base.DirectFiles), base)
	if err != nil || current != base {
		return errors.New("project review: direct conversation or artifacts changed")
	}
	return VerifyProjectDeliveryBaseline(ctx, path, base)
}

func directAcceptanceMatches(items []AcceptanceItemInput, base ProjectDeliveryBaseline) bool {
	if base.DirectReply {
		return len(items) == 1 && items[0].NodeID == "" && items[0].EvidenceClass == AcceptanceIndependentVerification && items[0].EvidenceRef == projectDirectReplyRef(base.DirectDigest)
	}
	paths := map[string]bool{}
	for _, p := range directReviewFiles(base.DirectFiles) {
		paths[p] = true
	}
	if len(paths) == 0 {
		return false
	}
	seen := map[string]bool{}
	for _, item := range items {
		if item.NodeID != "" || item.EvidenceClass != AcceptanceArtifact || !paths[item.EvidenceRef] {
			return false
		}
		seen[item.EvidenceRef] = true
	}
	return len(seen) == len(paths)
}

// The ordinary completion fallback can pick the latest run when no ID is
// supplied. A direct approval must never transfer to a newly started run.
func (s *Service) completeReviewedDirectTask(ctx context.Context, store *TaskStore, p projectCloseoutProposal) error {
	task, run, stamp, err := checkProjectCloseout(ctx, s, store, p.Ref.RootID, "complete_task", p.Args)
	if err != nil {
		return err
	}
	if run != nil || stamp != p.Stamp {
		return ErrProjectActionSubmitConflict
	}
	report, err := s.EvaluateCompletion(ctx, store, task, nil)
	if err != nil {
		return err
	}
	if !report.Passed || completionNeedsVerifier(nil, report) {
		return ErrProjectActionSubmitInvalid
	}
	return s.commitCompletion(ctx, store, task, nil, report, strings.TrimSpace(p.Args.Summary), p.Decision)
}

func projectDirectReplyRef(hash string) string { return projectNonfilePrefix + "reply:" + hash }

func projectDirectReplyEvidence(ctx context.Context, store *TaskStore, task Task, ref string) (projectNonfileSource, error) {
	digest, err := projectDirectExchange(ctx, store, task)
	if err != nil || ref != projectDirectReplyRef(digest) {
		return projectNonfileSource{}, errors.New("direct reply changed")
	}
	rows, err := NewActivityStore(store.db).List(ctx, task.ID)
	if err != nil {
		return projectNonfileSource{}, err
	}
	var body string
	for _, row := range rows {
		if !row.Hidden && row.Type == ActivityTypeAgentReply {
			body = row.Body
		}
	}
	if latest, err := projectDirectExchange(ctx, store, task); err != nil || latest != digest {
		return projectNonfileSource{}, errors.New("direct reply changed")
	}
	return projectNonfileSource{Reference: ref, Summary: body}, nil
}

func directReplyReviewed(ctx context.Context, svc *Service, store *TaskStore, task Task, node, ref string) bool {
	if svc == nil || store == nil || node != "" {
		return false
	}
	v, err := svc.ProjectDeliveryReviewStatus(ctx, task.RootID, task.ID, "")
	if err != nil || v.Status != "passed" || !v.Baseline.DirectReply || projectDirectReplyRef(v.Baseline.DirectDigest) != ref {
		return false
	}
	ask, err := NewPendingAskStore(store.db).GetPendingAskByDecisionID(ctx, ProjectActionIntentRequestID(v.ActionID))
	if err != nil || ask.TaskID != task.ID || ask.RootID != task.RootID || ask.ActionKind != "project.review" || ask.DecidedBy != PendingAskActorUser || ask.Status != PendingAskStatusExecuted {
		return false
	}
	path := task.WorktreePath
	if path == "" {
		path = store.root.RootPath
	}
	return verifyDirectReview(ctx, store, task, path, v.Baseline) == nil
}
