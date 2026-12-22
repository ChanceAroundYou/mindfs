package agentgw

import (
	"context"
	"errors"
	"time"
)

// ApprovalExecutor only dispatches; the caller owns the durable execution claim.
type ApprovalExecutor struct{ router *Router }

var ErrDispatchUnknown = errors.New("approval dispatch outcome unknown")

func (r *Router) DispatchClaimedApproval(ctx context.Context, a Approval, expires *time.Time) (int, error) {
	if r == nil || a.UserID == "" || a.TargetRootID == "" || a.TargetNode == "" {
		return 0, errors.New("approval router, owner or target unavailable")
	}
	exec := ApprovalExecutor{router: r}
	if err := exec.VerifyPrecondition(ctx, a); err != nil {
		return 0, err
	}
	if expires != nil && !time.Now().Before(*expires) {
		return 0, errors.New("approval expired before dispatch")
	}
	status, _, err := exec.executeAction(ctx, a)
	if status >= 500 || status == 408 {
		return status, errors.Join(ErrDispatchUnknown, err)
	}
	return status, err
}
