package kanban

import (
	"context"
	"errors"
	"strings"
)

type PostCommentServiceInput struct {
	RootID            string
	TaskID            string
	CommentID         string
	Author            string
	Role              string
	Body              string
	Type              string
	WorkflowChoice    string
	WorkflowVersionID string
	ExpectedNodeRunID string
}

func (s *Service) PostComment(ctx context.Context, in PostCommentServiceInput) (TaskActivity, ContinueRequest, error) {
	store, err := s.taskStore(in.RootID)
	if err != nil {
		return TaskActivity{}, ContinueRequest{}, err
	}
	act, req, err := store.PostComment(ctx, PostCommentInput{
		TaskID: in.TaskID, CommentID: in.CommentID, Author: in.Author, Role: in.Role,
		Body: strings.TrimSpace(in.Body), Type: in.Type,
		WorkflowChoice: in.WorkflowChoice, WorkflowVersionID: in.WorkflowVersionID,
		ExpectedNodeRunID: in.ExpectedNodeRunID,
	})
	if err != nil {
		return act, req, err
	}
	// Waiting-node delivery is explicit: the comment names the waiting Agent
	// NodeRun it answers (ExpectedNodeRunID). Opening the next attempt with the
	// comment body is the only delivery path; a plain session message would leave
	// the node waiting forever. The answer is idempotent on CommentID, so a
	// replay settles without opening a second attempt.
	if delivered, derr := s.deliverToWaitingNode(ctx, store, in, &req); delivered {
		return act, req, derr
	}
	// D3/D1: a comment submitted while the task has no active Agent NodeRun is
	// the start of a new execution phase. The comment itself stays pending_phase
	// (never retroactively bound to the node the driver is about to start).
	if req.Status == ContinueRequestPendingPhase {
		_ = s.WakeWorkflowRun(ctx, in.RootID, in.TaskID, "comment")
	}
	return act, req, nil
}

// deliverToWaitingNode settles an explicitly targeted waiting-node comment.
// Returns handled=false when this comment is not an explicit waiting-node
// answer, so the caller keeps its existing behavior.
func (s *Service) deliverToWaitingNode(ctx context.Context, store *TaskStore, in PostCommentServiceInput, req *ContinueRequest) (bool, error) {
	expected := strings.TrimSpace(in.ExpectedNodeRunID)
	retrySafe := req.Status == ContinueRequestQueued || req.Status == ContinueRequestNeedsUser
	if !retrySafe || expected == "" || req.NodeRunID != expected {
		return false, nil
	}
	nr, err := store.WorkflowNodeRunByID(ctx, req.NodeRunID)
	if err != nil {
		// A missing row means this was not an explicit waiting-node answer.
		// Any other lookup failure is a system error: reporting it as
		// handled=false would let the caller return success with the comment
		// still undelivered.
		if errors.Is(err, ErrWorkflowNodeRunNotFound) {
			return false, nil
		}
		return true, err
	}
	if nr.Status != NodeRunWaitingUser {
		return false, nil
	}
	_, _, aerr := s.AnswerWaitingWorkflowNode(ctx, in.RootID, in.TaskID, nr.ID, strings.TrimSpace(in.Body), in.CommentID)
	if aerr != nil {
		// Keep the persisted result honest: the comment was accepted but is not
		// delivered. needs_user stays visible and a retry may settle it.
		_ = store.SetWorkflowCommentStatus(ctx, in.TaskID, in.CommentID, ContinueRequestNeedsUser, req.NodeRunID, req.SessionKey)
		return true, aerr
	}
	if uerr := store.SetWorkflowCommentStatus(ctx, in.TaskID, in.CommentID, ContinueRequestConsumed, req.NodeRunID, req.SessionKey); uerr != nil {
		return true, uerr
	}
	// Keep the binding on the waiting Agent node: the comment answered that
	// node, and the replay target (ExpectedNodeRunID) must stay resolvable. The
	// concrete attempt is linked through user_answer_activity_id.
	req.Status = ContinueRequestConsumed
	return true, nil
}
