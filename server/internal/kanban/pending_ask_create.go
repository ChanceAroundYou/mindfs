package kanban

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

func (s *PendingAskStore) CreatePendingAsk(ctx context.Context, in PendingAskCreate) (PendingAsk, error) {
	return s.createPendingAsk(ctx, in, false)
}

// Only the owner policy dispatcher can start with a controller decision.
// A single INSERT publishes the claim and its audit fields together. A
// preexisting decision, including an old user card, is never advanced here.
func (s *PendingAskStore) createPendingAsk(ctx context.Context, in PendingAskCreate, ownerClaim bool) (PendingAsk, error) {
	if err := s.ready(); err != nil {
		return PendingAsk{}, err
	}
	s.createMu.Lock()
	defer s.createMu.Unlock()
	in.ID = strings.TrimSpace(in.ID)
	in.TaskID = strings.TrimSpace(in.TaskID)
	in.RunflowID = strings.TrimSpace(in.RunflowID)
	in.NodeID = strings.TrimSpace(in.NodeID)
	in.Source = PendingAskSource(strings.TrimSpace(string(in.Source)))
	in.Kind = PendingAskKind(strings.TrimSpace(string(in.Kind)))
	in.SessionKey = strings.TrimSpace(in.SessionKey)
	in.ToolCallID = strings.TrimSpace(in.ToolCallID)
	in.ActionKind = strings.TrimSpace(in.ActionKind)
	in.ActionSummary = strings.TrimSpace(in.ActionSummary)
	in.ActionReason = strings.TrimSpace(in.ActionReason)
	in.UserID = strings.TrimSpace(in.UserID)
	in.OriginNode = strings.TrimSpace(in.OriginNode)
	in.RootID = strings.TrimSpace(in.RootID)
	in.CallerRole = strings.TrimSpace(in.CallerRole)
	in.CallerAgent = strings.TrimSpace(in.CallerAgent)
	in.CallerOrigin = strings.TrimSpace(in.CallerOrigin)
	in.DecisionID = strings.TrimSpace(in.DecisionID)
	in.Questions = normalizePendingAskQuestions(in.Questions)
	if err := validatePendingAskCreate(in); err != nil {
		return PendingAsk{}, err
	}
	questionsJSON, err := marshalPendingAskQuestions(in.Questions)
	if err != nil {
		return PendingAsk{}, fmt.Errorf("%w: marshal questions: %v", ErrPendingAskInvalid, err)
	}
	targetJSON, err := marshalPendingAskObject(in.ActionTarget)
	if err != nil {
		return PendingAsk{}, fmt.Errorf("%w: marshal action target: %v", ErrPendingAskInvalid, err)
	}
	payloadJSON, err := marshalPendingAskObject(in.ActionPayload)
	if err != nil {
		return PendingAsk{}, fmt.Errorf("%w: marshal action payload: %v", ErrPendingAskInvalid, err)
	}
	preconditionJSON, err := marshalPendingAskObject(in.ActionPrecondition)
	if err != nil {
		return PendingAsk{}, fmt.Errorf("%w: marshal action precondition: %v", ErrPendingAskInvalid, err)
	}
	scopeJSON, err := marshalPendingAskStringSlice(in.AuthorizedScope)
	if err != nil {
		return PendingAsk{}, fmt.Errorf("%w: marshal authorized scope: %v", ErrPendingAskInvalid, err)
	}
	if in.ID == "" {
		in.ID = newID("ask")
	}
	if in.DecisionID != "" {
		existing, err := s.GetPendingAskByDecisionID(ctx, in.DecisionID)
		if err == nil {
			return pendingAskDecisionReplay(existing, in)
		}
		if !errors.Is(err, ErrPendingAskNotFound) {
			return PendingAsk{}, err
		}
	}
	now := s.clock()
	createdAt := now
	if !in.CreatedAt.IsZero() {
		createdAt = in.CreatedAt.UTC()
	}
	expiresAt := ""
	if in.ExpiresAt != nil && !in.ExpiresAt.IsZero() {
		expiresAt = formatPendingAskTime(*in.ExpiresAt)
	}
	status := PendingAskStatusPending
	var token, claimant, claimTime, actor, user, note string
	if ownerClaim {
		if in.Source != PendingAskSourceActionGate || in.Kind != PendingAskKindApproval || in.CallerRole != "router" ||
			in.TaskID == "" || in.RootID == "" || in.DecisionID == "" ||
			(in.ActionKind != PendingAskActionProjectStartWorkflow && !isProjectCloseoutAction(in.ActionKind)) {
			return PendingAsk{}, ErrPendingAskUnauthorized
		}
		status = PendingAskStatusExecuting
		expiresAt = ""
		token, claimant, claimTime = newID("exec"), projectOwnerDecision, formatPendingAskTime(now)
		actor, user, note = string(PendingAskActorController), in.UserID, projectOwnerDecision
	}
	_, err = s.db.ExecContext(ctx, `
INSERT INTO pending_asks (`+pendingAskColumns+`) VALUES (`+
		strings.TrimSuffix(strings.Repeat("?, ", 48), ", ")+`)`,
		in.ID, in.TaskID, in.RunflowID, in.NodeID, string(in.Source), string(in.Kind),
		in.SessionKey, in.ToolCallID, questionsJSON, targetJSON, in.ActionKind, payloadJSON,
		preconditionJSON, in.ActionSummary, in.ActionReason, in.UserID, in.OriginNode, in.RootID,
		in.CallerRole, in.CallerAgent, in.CallerOrigin, scopeJSON, in.DecisionID, expiresAt,
		string(status), "", "", "", "", "",
		token, claimant, claimTime, "{}", "",
		"", "", "", "",
		actor, user, note, claimTime,
		"", "", "",
		formatPendingAskTime(createdAt), formatPendingAskTime(now))
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique constraint") {
			if in.DecisionID != "" {
				existing, getErr := s.GetPendingAskByDecisionID(ctx, in.DecisionID)
				if getErr == nil {
					return pendingAskDecisionReplay(existing, in)
				}
				if !errors.Is(getErr, ErrPendingAskNotFound) {
					return PendingAsk{}, getErr
				}
			}
			return PendingAsk{}, ErrPendingAskExists
		}
		return PendingAsk{}, fmt.Errorf("insert pending ask: %w", err)
	}
	return s.GetPendingAsk(ctx, in.ID)
}
