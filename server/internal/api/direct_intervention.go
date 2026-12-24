package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"mindfs/server/internal/kanban"
)

// Project Router 3d（G-WTQ）：HTTP 与 WebSocket 的人类消息共用这一条受管会话检查。
// 纯咨询记录为 observed、不形成 fence；instruction/stop 形成 pending fence；
// stop 立即走控制路径且不再把停止文本投递给 Worker。

type directInterventionAPIInput struct {
	RootID     string
	SessionKey string
	Content    string
	Source     string
	Kind       string
	RequestID  string
	At         time.Time
}

type directInterventionOutcome struct {
	Managed       bool
	StopHandled   bool
	Record        *kanban.DirectIntervention
	RecordCreated bool
}

type directInterventionAPIError struct {
	Status  int
	Code    string
	Message string
}

func applySessionDirectIntervention(ctx context.Context, app *AppContext, in directInterventionAPIInput) (directInterventionOutcome, *directInterventionAPIError) {
	if app == nil || app.Kanban == nil {
		return directInterventionOutcome{}, nil
	}
	svc, err := app.GetKanbanService()
	if err != nil {
		return directInterventionOutcome{}, mapDirectInterventionError(err)
	}
	target, managed, err := svc.ResolveDirectInterventionTarget(ctx, in.RootID, in.SessionKey)
	if err != nil {
		return directInterventionOutcome{}, mapDirectInterventionError(err)
	}
	if !managed {
		return directInterventionOutcome{}, nil
	}
	kind := strings.TrimSpace(in.Kind)
	if kind == "" {
		kind = kanban.DirectInterventionKindInstruction
	}
	switch kind {
	case kanban.DirectInterventionKindInstruction, kanban.DirectInterventionKindConsultation, kanban.DirectInterventionKindStop:
	default:
		return directInterventionOutcome{}, &directInterventionAPIError{
			Status: 400, Code: "direct_intervention_invalid",
			Message: fmt.Sprintf("unknown intervention_kind %q", in.Kind),
		}
	}
	userID := strings.TrimSpace(app.RuntimeUserID())
	if userID == "" {
		return directInterventionOutcome{}, &directInterventionAPIError{
			Status: 403, Code: "direct_intervention_user_required",
			Message: "authorized user required for managed session intervention",
		}
	}
	input := kanban.DirectInterventionInput{
		InterventionID: directInterventionID(in.RootID, target.TaskID, in.SessionKey, in.RequestID),
		RootID:         in.RootID, TaskID: target.TaskID, SessionKey: in.SessionKey,
		RunflowID: target.RunflowID, RunflowNodeID: target.RunflowNodeID, NodeID: target.NodeID,
		UserID: userID, Source: in.Source, Kind: kind,
		BindingVersion: target.BindingVersion, ExecutionGen: target.ExecutionGen,
		Body: in.Content, At: in.At,
	}
	if kind == kanban.DirectInterventionKindStop {
		rec, created, err := svc.StopDirectIntervention(ctx, input)
		if err != nil {
			return directInterventionOutcome{}, mapDirectInterventionError(err)
		}
		return directInterventionOutcome{Managed: true, StopHandled: true, Record: &rec, RecordCreated: created}, nil
	}
	rec, created, err := svc.RecordDirectIntervention(ctx, input)
	if err != nil {
		return directInterventionOutcome{}, mapDirectInterventionError(err)
	}
	return directInterventionOutcome{Managed: true, Record: &rec, RecordCreated: created}, nil
}

func directInterventionID(rootID, taskID, sessionKey, requestID string) string {
	requestID = strings.TrimSpace(requestID)
	if requestID != "" {
		sum := sha256.Sum256([]byte(rootID + "\x00" + taskID + "\x00" + sessionKey + "\x00" + requestID))
		return "di-" + hex.EncodeToString(sum[:12])
	}
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err == nil {
		return "di-" + hex.EncodeToString(raw[:])
	}
	return fmt.Sprintf("di-%d", time.Now().UnixNano())
}

func mapDirectInterventionError(err error) *directInterventionAPIError {
	status := 500
	code := "direct_intervention_failed"
	switch {
	case errors.Is(err, kanban.ErrDirectInterventionInvalid):
		status, code = 400, "direct_intervention_invalid"
	case errors.Is(err, kanban.ErrDirectInterventionConflict):
		status, code = 409, "direct_intervention_conflict"
	case errors.Is(err, kanban.ErrDirectInterventionNotFound):
		status, code = 404, "direct_intervention_not_found"
	case errors.Is(err, kanban.ErrDirectInterventionUnavailable):
		status, code = 503, "direct_intervention_unavailable"
	}
	return &directInterventionAPIError{Status: status, Code: code, Message: err.Error()}
}

// applyWSDirectIntervention 让 WebSocket 人类消息与 HTTP 共用受管检查，
// 并在拒绝或已完成明确停止时直接回包并让调用方结束本次异步处理。
func (h *WSHandler) applyWSDirectIntervention(ctx context.Context, conn *websocket.Conn, clientID string, req WSRequest, rootID, key, content, requestID, kind string, at time.Time) (string, bool) {
	outcome, apiErr := applySessionDirectIntervention(ctx, h.AppContext, directInterventionAPIInput{
		RootID: rootID, SessionKey: key, Content: content,
		Source: kanban.DirectInterventionSourceWebSocket, Kind: kind,
		RequestID: requestID, At: at,
	})
	if apiErr != nil {
		h.sendWSError(conn, clientID, req.ID, apiErr.Code, apiErr.Message)
		return "", true
	}
	if outcome.Managed && (outcome.StopHandled || !outcome.RecordCreated) {
		if requestID != "" {
			h.recordClientRequestSession(requestID, key)
		}
		h.sendWSAcceptedAt(conn, clientID, requestID, rootID, key, at, "")
		return "", true
	}
	if outcome.Managed && outcome.Record != nil {
		return outcome.Record.Kind, false
	}
	return "", false
}

func isConsultationInterventionJob(job sessionMessageJob) bool {
	return job.DirectInterventionKind == kanban.DirectInterventionKindConsultation
}

func addDirectInterventionFields(payload map[string]any, outcome directInterventionOutcome) {
	if !outcome.Managed || outcome.Record == nil {
		return
	}
	payload["intervention_id"] = outcome.Record.InterventionID
	payload["intervention_kind"] = outcome.Record.Kind
	payload["intervention_state"] = outcome.Record.State
	payload["input_version"] = outcome.Record.InputVersion
}
