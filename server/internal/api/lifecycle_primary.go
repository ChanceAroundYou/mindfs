package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"mindfs/server/internal/actionclass"
)

const lifecycleRecheckPath = "/api/lifecycle/grants/recheck"

// 仅在已授权的转发调用仍在途时接受目标复核。使用原始受管身份和参数，
// 不能仅凭节点令牌或目标缓存中的委托发起一次新动作。
type pendingGrant struct {
	request actionclass.Request
	want    actionclass.GrantRequest
	permit  actionclass.ExecutionPermit
	ctx     context.Context
}

type lifecycleCheck struct {
	Record actionclass.GrantRecord `json:"record"`
	Owner  string                  `json:"owner"`
}

func (h *HTTPHandler) handleLifecycleRecheck(w http.ResponseWriter, r *http.Request) {
	if !h.NodeRole.IsController() || !h.lifecycleNodeTokenOK(r) || h.LifecyclePrimaryCheck == nil {
		writeLifecycleGateError(w, actionclass.ErrGrantRecheck)
		return
	}
	var check lifecycleCheck
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&check); err != nil {
		writeLifecycleGateError(w, actionclass.ErrGrantInvalidPermit)
		return
	}
	rec := check.Record
	value, found := h.pendingGrants.Load(rec.ActionID)
	if !found || rec.State != actionclass.GrantGranted || rec.Permit == nil || rec.LaunchAttempted || rec.StopRequested {
		writeLifecycleGateError(w, actionclass.ErrGrantInvalidPermit)
		return
	}
	pending := value.(pendingGrant)
	if pending.ctx.Err() != nil || pending.permit != *rec.Permit || validateLifecyclePermit(rec, pending.permit) != nil ||
		validateLifecycleBinding(pending.want, rec) != nil {
		writeLifecycleGateError(w, actionclass.ErrGrantInvalidPermit)
		return
	}
	if err := h.LifecyclePrimaryCheck(r.Context(), pending.request, pending.want, check.Owner); err != nil {
		writeLifecycleGateError(w, err)
		return
	}
	if pending.ctx.Err() != nil {
		writeLifecycleGateError(w, actionclass.ErrGrantConnection)
		return
	}
	respondJSON(w, http.StatusOK, pending.permit)
}

func (h *HTTPHandler) RecheckPrimaryGrant(ctx context.Context, rec actionclass.GrantRecord, owner string) error {
	if h.AgentRouter == nil || !h.DispatchRemoteEnabled || h.DispatchNodeToken == "" || rec.Permit == nil {
		return actionclass.ErrGrantRecheck
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	body, err := json.Marshal(lifecycleCheck{rec, owner})
	if err != nil {
		return err
	}
	resp, err := h.AgentRouter.CheckPrimaryGrant(ctx, rec.ActorID, lifecycleRecheckPath, body, map[string]string{dispatchNodeTokenHeader: h.DispatchNodeToken})
	var permit actionclass.ExecutionPermit
	if err != nil || resp.StatusCode != http.StatusOK || json.Unmarshal(resp.Body, &permit) != nil || permit != *rec.Permit {
		return actionclass.ErrGrantRecheck
	}
	return nil
}

func validateLifecycleBinding(want actionclass.GrantRequest, got actionclass.GrantRecord) error {
	if got.ActionID != want.ActionID || got.TaskID != want.TaskID || got.ProjectID != want.ProjectID ||
		got.TargetNode != want.TargetNode || got.RootID != want.RootID || got.RootInstance != want.RootInstance ||
		got.RequiresApproval != want.RequiresApproval || got.Revision != want.Revision || got.Action != want.Action || got.Resource != want.Resource ||
		got.ParamsDigest != want.ParamsDigest || got.ActorID != want.ActorID || got.ActorRole != want.ActorRole ||
		got.SessionKey != want.SessionKey || got.MandateTaskID != want.MandateTaskID ||
		got.MandateGeneration != want.MandateGeneration || got.DecisionVersion != want.DecisionVersion ||
		!sameStringSlice(got.Scopes, want.Scopes) {
		return errors.New("prepared grant binding does not match authorized request")
	}
	return nil
}

func validateLifecyclePrepared(want actionclass.GrantRequest, got actionclass.GrantRecord) error {
	if err := validateLifecycleBinding(want, got); err != nil {
		return err
	}
	if got.State != actionclass.GrantPrepared {
		return errors.New("prepared grant is not in prepared state")
	}
	if strings.TrimSpace(got.ConnectionID) == "" || strings.TrimSpace(got.ExecutionInstance) == "" {
		return errors.New("prepared grant has no bound connection or execution instance")
	}
	return nil
}

func validateLifecyclePermit(rec actionclass.GrantRecord, permit actionclass.ExecutionPermit) error {
	if !permit.Granted || permit.Revoked || strings.TrimSpace(permit.PermitID) == "" {
		return errors.New("execution permit is not valid")
	}
	if permit.ActionID != rec.ActionID || permit.TargetNode != rec.TargetNode ||
		permit.ExecutionInstance != rec.ExecutionInstance || permit.ConnectionID != rec.ConnectionID ||
		permit.MandateGeneration != rec.MandateGeneration || permit.DecisionVersion != rec.DecisionVersion {
		return errors.New("execution permit binding does not match prepared grant")
	}
	return nil
}

func sameStringSlice(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
