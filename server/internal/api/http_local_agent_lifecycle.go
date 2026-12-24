package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/kanban"

	"github.com/go-chi/chi/v5"
)

const (
	lifecycleOriginNodeHeaderName      = "X-MindFS-Origin-Node"
	lifecycleExecutionPermitHeaderName = "X-MindFS-Execution-Permit"
	lifecycleGrantPreparePath          = "/api/lifecycle/grants/prepare"
	lifecycleGrantCommitPath           = "/api/lifecycle/grants/commit"
)

// lifecycleTaskParamsDigest 绑定真实转发参数：方法、任务动作路径与原始请求体。
// 目标端在消费许可前按实际到达的请求重算并比对。
func lifecycleTaskParamsDigest(method, suffix string, body []byte) string {
	h := sha256.New()
	_, _ = h.Write([]byte(strings.ToUpper(strings.TrimSpace(method))))
	_, _ = h.Write([]byte{'\n'})
	_, _ = h.Write([]byte(strings.TrimSpace(suffix)))
	_, _ = h.Write([]byte{'\n'})
	_, _ = h.Write(body)
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

func lifecycleConnectionID(originNode, targetNode, instance string) string {
	return "conn:" + strings.TrimSpace(originNode) + "->" + strings.TrimSpace(targetNode) + "@" + strings.TrimSpace(instance)
}

func lifecycleNodeID(h *HTTPHandler) string {
	return firstNonEmpty(h.NodeID, h.NodeName)
}

func lifecycleExecutionInstance(h *HTTPHandler) string {
	return firstNonEmpty(h.InstanceID, h.NodeID, h.NodeName)
}

func (h *HTTPHandler) lifecycleNodeTokenOK(r *http.Request) bool {
	token := strings.TrimSpace(h.DispatchNodeToken)
	if token == "" {
		return false
	}
	got := strings.TrimSpace(r.Header.Get(dispatchNodeTokenHeader))
	return subtle.ConstantTimeCompare([]byte(got), []byte(token)) == 1
}

func writeLifecycleFailure(w http.ResponseWriter, status int, code, msg string) {
	respondJSON(w, status, map[string]any{
		"error": msg, "action_status": "fail_closed", "code": code,
		"exit_code": 13, "message": msg,
	})
}

func writeLifecycleGateError(w http.ResponseWriter, err error) {
	status, code := http.StatusForbidden, "grant_recheck"
	switch {
	case errors.Is(err, actionclass.ErrGrantNotFound):
		status, code = http.StatusConflict, "grant_not_found"
	case errors.Is(err, actionclass.ErrGrantReplay):
		status, code = http.StatusConflict, "grant_replay"
	case errors.Is(err, actionclass.ErrGrantAlreadyIssued), errors.Is(err, actionclass.ErrGrantAlreadyLaunched):
		status, code = http.StatusConflict, "grant_already_launched"
	case errors.Is(err, actionclass.ErrGrantCancelled):
		status, code = http.StatusConflict, "grant_cancelled"
	case errors.Is(err, actionclass.ErrGrantPermitRevoked):
		status, code = http.StatusConflict, "grant_permit_revoked"
	case errors.Is(err, actionclass.ErrGrantResourceBusy):
		status, code = http.StatusConflict, "grant_resource_busy"
	case errors.Is(err, actionclass.ErrGrantStaleVersion):
		status, code = http.StatusForbidden, string(actionclass.CodeMandateStale)
	case errors.Is(err, actionclass.ErrGrantMandate):
		status, code = http.StatusForbidden, string(actionclass.CodeMandateMissing)
	case errors.Is(err, actionclass.ErrGrantProhibited):
		status, code = http.StatusForbidden, string(actionclass.CodeProhibited)
	case errors.Is(err, actionclass.ErrGrantApproval):
		status, code = http.StatusForbidden, string(actionclass.CodeApprovalInvalid)
	case errors.Is(err, actionclass.ErrGrantConnection), errors.Is(err, actionclass.ErrGrantInvalidPermit):
		status, code = http.StatusForbidden, "grant_connection"
	}
	writeLifecycleFailure(w, status, code, err.Error())
}

func deterministicLifecycleActionID(req actionclass.Request, targetNode, taskID, paramsDigest string, decision agentgw.PolicyDecision) string {
	h := sha256.New()
	for _, part := range []string{
		req.Actor.UserID, string(req.Actor.Role), req.Actor.NodeID, req.Actor.RootID,
		req.Actor.SessionKey, string(req.Action), targetNode, req.Target.ProjectRef.ProjectID,
		taskID, paramsDigest, decision.Scopes[0],
	} {
		_, _ = h.Write([]byte(part))
		_, _ = h.Write([]byte{0})
	}
	return "lc-" + hex.EncodeToString(h.Sum(nil))[:24]
}

// forwardLifecycleTaskStart 是 1bc 源端生产转发：主控在线授权后，经
// agentgw.Router.DoNodeHeaders 在目标端准备资源、按控制端决定签发一次性许可，
// 再携带许可把真实启动请求转发到目标端 /api/tasks/{id}/start。
func (h *HTTPHandler) forwardLifecycleTaskStart(
	w http.ResponseWriter,
	r *http.Request,
	identity agentgw.CallerIdentity,
	targetNode, suffix string,
	body []byte,
	pin agentgw.PolicyInput,
	decision agentgw.PolicyDecision,
) {
	if h.AgentRouter == nil || strings.TrimSpace(h.DispatchNodeToken) == "" {
		writeLifecycleFailure(w, http.StatusServiceUnavailable, "grant_router_unavailable", "cross-node lifecycle routing or node token unavailable")
		return
	}
	req, _ := h.localAgentActionRequest(r, pin)
	ref := req.Target.ProjectRef
	taskID := firstNonEmpty(pin.TargetTaskID, taskIDFromTaskSuffix(suffix))
	if ref.ProjectID == "" || ref.RootID == "" || ref.NodeID == "" || taskID == "" {
		writeLifecycleFailure(w, http.StatusForbidden, "grant_target_invalid", "target project reference or task missing")
		return
	}
	if decision.MandateGeneration <= 0 || decision.DecisionVersion <= 0 || len(decision.Scopes) == 0 {
		writeLifecycleFailure(w, http.StatusForbidden, string(actionclass.CodeMandateMissing), "authorization decision is not bound to an effective mandate")
		return
	}
	paramsDigest := lifecycleTaskParamsDigest(r.Method, suffix, body)
	actionID := strings.TrimSpace(req.Target.ActionID)
	if actionID == "" {
		actionID = deterministicLifecycleActionID(req, targetNode, taskID, paramsDigest, decision)
	}
	if len(actionID) > 256 {
		writeLifecycleFailure(w, http.StatusBadRequest, "grant_action_id_invalid", "action id too long")
		return
	}
	originNode := lifecycleNodeID(h)
	want := actionclass.GrantRequest{
		ActionID: actionID, TaskID: taskID, ProjectID: ref.ProjectID,
		TargetNode: ref.NodeID, RootID: ref.RootID, RootInstance: ref.RootInstance,
		Revision: ref.Revision, Action: string(pin.Action), Resource: "task:" + taskID,
		ParamsDigest: paramsDigest, MandateGeneration: decision.MandateGeneration,
		DecisionVersion: decision.DecisionVersion,
		ActorID:         req.Actor.UserID, ActorRole: string(req.Actor.Role),
		SessionKey: req.Actor.SessionKey, MandateTaskID: req.Actor.TaskID,
		Scopes: append([]string(nil), decision.Scopes...),
	}
	headers := map[string]string{
		dispatchNodeTokenHeader:       h.DispatchNodeToken,
		lifecycleOriginNodeHeaderName: originNode,
	}
	prepBody, _ := json.Marshal(want)
	resp, err := h.AgentRouter.DoNodeHeaders(r.Context(), identity.UserID, targetNode, http.MethodPost, lifecycleGrantPreparePath, prepBody, headers)
	if err != nil {
		writeLifecycleFailure(w, http.StatusBadGateway, "grant_forward_failed", err.Error())
		return
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		h.writeAgentResponse(w, resp, nil)
		return
	}
	var prepared actionclass.GrantRecord
	if err := json.Unmarshal(resp.Body, &prepared); err != nil {
		writeLifecycleFailure(w, http.StatusBadGateway, "grant_prepare_invalid", "target prepare response invalid")
		return
	}
	if err := validateLifecyclePrepared(want, prepared); err != nil {
		writeLifecycleFailure(w, http.StatusForbidden, "grant_binding_mismatch", err.Error())
		return
	}
	commitBody, _ := json.Marshal(struct {
		ActionID string                    `json:"action_id"`
		Decision actionclass.GrantDecision `json:"decision"`
	}{
		ActionID: prepared.ActionID,
		Decision: actionclass.GrantDecision{
			DecisionVersion: prepared.DecisionVersion, MandateGeneration: prepared.MandateGeneration,
			MandateValid: true, Prohibited: false, ApprovalValid: true,
			TargetNode: prepared.TargetNode, ExecutionInstance: prepared.ExecutionInstance,
			ConnectionID: prepared.ConnectionID,
		},
	})
	resp, err = h.AgentRouter.DoNodeHeaders(r.Context(), identity.UserID, targetNode, http.MethodPost, lifecycleGrantCommitPath, commitBody, headers)
	if err != nil {
		writeLifecycleFailure(w, http.StatusBadGateway, "grant_forward_failed", err.Error())
		return
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		h.writeAgentResponse(w, resp, nil)
		return
	}
	var permit actionclass.ExecutionPermit
	if err := json.Unmarshal(resp.Body, &permit); err != nil {
		writeLifecycleFailure(w, http.StatusBadGateway, "grant_commit_invalid", "target commit response invalid")
		return
	}
	if err := validateLifecyclePermit(prepared, permit); err != nil {
		writeLifecycleFailure(w, http.StatusForbidden, "grant_binding_mismatch", err.Error())
		return
	}
	permitJSON, _ := json.Marshal(permit)
	headers[lifecycleExecutionPermitHeaderName] = string(permitJSON)
	query, qerr := prepareLocalAgentForwardQuery(r.URL.RawQuery, false, identity.RootID, false)
	if qerr != nil {
		respondError(w, http.StatusBadRequest, qerr)
		return
	}
	path := "/api/tasks" + suffix
	if query != "" {
		path += "?" + query
	}
	resp, err = h.AgentRouter.DoNodeHeaders(r.Context(), identity.UserID, targetNode, r.Method, path, body, headers)
	if err != nil {
		writeLifecycleFailure(w, http.StatusBadGateway, "grant_forward_failed", err.Error())
		return
	}
	h.writeAgentResponse(w, resp, nil)
}

func validateLifecyclePrepared(want actionclass.GrantRequest, got actionclass.GrantRecord) error {
	if got.ActionID != want.ActionID || got.TaskID != want.TaskID || got.ProjectID != want.ProjectID ||
		got.TargetNode != want.TargetNode || got.RootID != want.RootID || got.RootInstance != want.RootInstance ||
		got.Revision != want.Revision || got.Action != want.Action || got.Resource != want.Resource ||
		got.ParamsDigest != want.ParamsDigest || got.ActorID != want.ActorID || got.ActorRole != want.ActorRole ||
		got.SessionKey != want.SessionKey || got.MandateTaskID != want.MandateTaskID ||
		got.MandateGeneration != want.MandateGeneration || got.DecisionVersion != want.DecisionVersion ||
		!sameStringSlice(got.Scopes, want.Scopes) {
		return errors.New("prepared grant binding does not match authorized request")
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

// handleLifecycleGrantPrepare 是目标端准备端点：节点令牌鉴权后登记准备记录、
// 锁住任务资源，并把动作登记到目标端作用域台账。
func (h *HTTPHandler) handleLifecycleGrantPrepare(w http.ResponseWriter, r *http.Request) {
	if !h.lifecycleNodeTokenOK(r) {
		writeLifecycleFailure(w, http.StatusUnauthorized, "invalid_node_token", "invalid node token")
		return
	}
	if h.LifecycleTargetGate == nil {
		writeLifecycleFailure(w, http.StatusServiceUnavailable, "grant_gate_unavailable", "target lifecycle gate unavailable")
		return
	}
	originNode := strings.TrimSpace(r.Header.Get(lifecycleOriginNodeHeaderName))
	if originNode == "" {
		writeLifecycleFailure(w, http.StatusBadRequest, "grant_origin_required", "origin node header required")
		return
	}
	var req actionclass.GrantRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeLifecycleFailure(w, http.StatusBadRequest, "grant_invalid_request", "invalid grant request")
		return
	}
	if err := h.prepareLifecycleGrantRequest(r.Context(), originNode, &req); err != nil {
		writeLifecycleFailure(w, http.StatusForbidden, "grant_invalid_request", err.Error())
		return
	}
	rec, err := h.LifecycleTargetGate.Prepare(r.Context(), req)
	if err != nil {
		writeLifecycleGateError(w, err)
		return
	}
	if err := h.recordLifecycleAuthorizedAction(r.Context(), req, req.Scopes[0]); err != nil {
		writeLifecycleFailure(w, http.StatusInternalServerError, "grant_record_failed", err.Error())
		return
	}
	respondJSON(w, http.StatusOK, rec)
}

func (h *HTTPHandler) prepareLifecycleGrantRequest(ctx context.Context, originNode string, req *actionclass.GrantRequest) error {
	if req == nil {
		return errors.New("grant request missing")
	}
	if strings.TrimSpace(req.ActionID) == "" || strings.TrimSpace(req.TaskID) == "" ||
		strings.TrimSpace(req.ProjectID) == "" || strings.TrimSpace(req.RootID) == "" ||
		strings.TrimSpace(req.RootInstance) == "" || strings.TrimSpace(req.ParamsDigest) == "" ||
		strings.TrimSpace(req.ActorID) == "" || strings.TrimSpace(req.ActorRole) == "" {
		return errors.New("grant request missing required binding fields")
	}
	if req.Action != string(actionclass.ActionTaskStart) {
		return errors.New("lifecycle grant only covers task start")
	}
	if req.MandateGeneration <= 0 || req.DecisionVersion <= 0 {
		return errors.New("grant decision version or mandate generation missing")
	}
	if len(req.Scopes) == 0 {
		return errors.New("grant scopes required")
	}
	scope := strings.TrimSpace(req.Scopes[0])
	if scope == "" {
		return errors.New("grant scope empty")
	}
	for _, s := range req.Scopes[1:] {
		if strings.TrimSpace(s) != scope {
			return errors.New("target action registry supports one bound scope per action")
		}
	}
	nodeID := lifecycleNodeID(h)
	if h.ProjectRefs == nil {
		return errors.New("project ref resolver unavailable")
	}
	ref, err := h.ProjectRefs.ResolveProjectRef(nodeID, req.RootID)
	if err != nil {
		return err
	}
	if ref.ProjectID != req.ProjectID || ref.NodeID != nodeID || ref.RootID != req.RootID ||
		ref.RootInstance != req.RootInstance || ref.Revision != req.Revision {
		return errors.New("grant project reference does not match target local project map")
	}
	if req.TargetNode != "" && req.TargetNode != ref.NodeID {
		return errors.New("grant target node does not match resolved project ref")
	}
	instance := lifecycleExecutionInstance(h)
	req.TargetNode = ref.NodeID
	req.Resource = "task:" + req.TaskID
	req.ExecutionInstance = instance
	req.ConnectionID = lifecycleConnectionID(originNode, ref.NodeID, instance)
	return nil
}

func (h *HTTPHandler) recordLifecycleAuthorizedAction(ctx context.Context, req actionclass.GrantRequest, scope string) error {
	if h.AppContext == nil || h.AppContext.Kanban == nil {
		return errors.New("kanban service unavailable")
	}
	store, err := h.AppContext.Kanban.TaskStoreForRoot(req.RootID)
	if err != nil {
		return err
	}
	own := kanban.NewProjectOwnership(store, req.TargetNode, nil)
	ref := controlsync.ProjectRef{
		ProjectID: req.ProjectID, NodeID: req.TargetNode, RootID: req.RootID,
		RootInstance: req.RootInstance, Revision: req.Revision,
	}
	return own.RecordAuthorizedAction(ctx, ref, kanban.ProjectAuthorizedAction{ActionID: req.ActionID, Scope: scope})
}

// handleLifecycleGrantCommit 是目标端提交端点：只接受携带节点令牌且绑定到
// 本机执行实例/连接的控制端决定。
func (h *HTTPHandler) handleLifecycleGrantCommit(w http.ResponseWriter, r *http.Request) {
	if !h.lifecycleNodeTokenOK(r) {
		writeLifecycleFailure(w, http.StatusUnauthorized, "invalid_node_token", "invalid node token")
		return
	}
	if h.LifecycleTargetGate == nil {
		writeLifecycleFailure(w, http.StatusServiceUnavailable, "grant_gate_unavailable", "target lifecycle gate unavailable")
		return
	}
	originNode := strings.TrimSpace(r.Header.Get(lifecycleOriginNodeHeaderName))
	if originNode == "" {
		writeLifecycleFailure(w, http.StatusBadRequest, "grant_origin_required", "origin node header required")
		return
	}
	var payload struct {
		ActionID string                    `json:"action_id"`
		Decision actionclass.GrantDecision `json:"decision"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&payload); err != nil {
		writeLifecycleFailure(w, http.StatusBadRequest, "grant_invalid_request", "invalid commit request")
		return
	}
	nodeID, instance := lifecycleNodeID(h), lifecycleExecutionInstance(h)
	if strings.TrimSpace(payload.ActionID) == "" ||
		payload.Decision.TargetNode != nodeID || payload.Decision.ExecutionInstance != instance ||
		payload.Decision.ConnectionID != lifecycleConnectionID(originNode, nodeID, instance) {
		writeLifecycleFailure(w, http.StatusForbidden, "grant_connection", "commit decision is not bound to this target connection")
		return
	}
	permit, err := h.LifecycleTargetGate.Commit(r.Context(), payload.ActionID, payload.Decision)
	if err != nil {
		writeLifecycleGateError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, permit)
}

// handleLifecyclePermitTaskStart 是目标端真实启动入口的许可消费点：只有带
// 节点令牌与已提交许可的转发请求会走这里；本机 UI/CLI 请求没有该头时保持原路径。
func (h *HTTPHandler) handleLifecyclePermitTaskStart(w http.ResponseWriter, r *http.Request, actionVerb string) {
	if !h.lifecycleNodeTokenOK(r) {
		writeLifecycleFailure(w, http.StatusUnauthorized, "invalid_node_token", "invalid node token")
		return
	}
	if h.LifecycleTargetGate == nil {
		writeLifecycleFailure(w, http.StatusServiceUnavailable, "grant_gate_unavailable", "target lifecycle gate unavailable")
		return
	}
	var permit actionclass.ExecutionPermit
	raw := strings.TrimSpace(r.Header.Get(lifecycleExecutionPermitHeaderName))
	if err := json.Unmarshal([]byte(raw), &permit); err != nil || !permit.Granted || permit.Revoked ||
		strings.TrimSpace(permit.ActionID) == "" || strings.TrimSpace(permit.TargetNode) == "" ||
		strings.TrimSpace(permit.ExecutionInstance) == "" || strings.TrimSpace(permit.ConnectionID) == "" {
		writeLifecycleFailure(w, http.StatusForbidden, "grant_invalid_permit", "execution permit invalid or unbound")
		return
	}
	taskID := strings.TrimSpace(chi.URLParam(r, "id"))
	originNode := strings.TrimSpace(r.Header.Get(lifecycleOriginNodeHeaderName))
	if taskID == "" || originNode == "" {
		writeLifecycleFailure(w, http.StatusBadRequest, "grant_target_invalid", "task or origin node missing")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		writeLifecycleFailure(w, http.StatusBadRequest, "grant_invalid_request", "read request body failed")
		return
	}
	rec, ok := h.LifecycleTargetGate.Record(permit.ActionID)
	if !ok {
		writeLifecycleGateError(w, actionclass.ErrGrantNotFound)
		return
	}
	nodeID, instance := lifecycleNodeID(h), lifecycleExecutionInstance(h)
	digest := lifecycleTaskParamsDigest(r.Method, "/"+taskID+"/"+actionVerb, body)
	if rec.TaskID != taskID || rec.Action != string(actionclass.ActionTaskStart) ||
		rec.ProjectID == "" || rec.ActorID == "" || rec.ParamsDigest == "" || rec.ParamsDigest != digest {
		writeLifecycleFailure(w, http.StatusForbidden, "grant_binding_mismatch", "request parameters or task do not match granted action")
		return
	}
	wantConn := lifecycleConnectionID(originNode, nodeID, instance)
	if rec.TargetNode != nodeID || permit.TargetNode != nodeID ||
		rec.ExecutionInstance != instance || permit.ExecutionInstance != instance ||
		rec.ConnectionID != wantConn || permit.ConnectionID != wantConn ||
		permit.MandateGeneration != rec.MandateGeneration || permit.DecisionVersion != rec.DecisionVersion {
		writeLifecycleFailure(w, http.StatusForbidden, "grant_connection", "permit does not bind to this target connection and execution instance")
		return
	}
	conn := actionclass.TargetConnection{ID: wantConn, Instance: instance, TargetNode: nodeID, Connected: true}
	result, err := h.LifecycleTargetGate.Start(r.Context(), conn, permit)
	if err != nil {
		writeLifecycleGateError(w, err)
		return
	}
	if h.AppContext != nil && h.AppContext.Kanban != nil {
		if detail, derr := h.AppContext.Kanban.GetTask(r.Context(), rec.RootID, rec.TaskID); derr == nil {
			respondJSON(w, http.StatusOK, detail)
			return
		}
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"task_id": rec.TaskID, "started": true, "process_id": result.ProcessID,
	})
}
