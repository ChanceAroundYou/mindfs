package mindfs

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	projectref "mindfs/server/internal/controlsync/projectref"
)

// Project Router 3a 任务事件投递（G-WTQ）：仅服务内部使用的显式任务事件入口。
// 事件消息与 ProjectInbox 收据同事务落库；收据保持 batch.RequestID 原号，
// 消息以内部来源/时间线标记并通过 task-event:<requestID> 关联。普通 POST 的
// event/背景没有这条内部关联，不进入消费，也不产生用户待答。
const (
	projectTaskEventKind          = "project_task_event"
	projectTaskEventSource        = "task_wake"
	projectTaskEventTimeline      = "task_wake"
	projectTaskEventClientPrefix  = "task-event:"
	projectTaskEventPayloadPrefix = `{"kind":"project_task_event"`
)

type projectTaskEventTarget struct {
	UserID     string `json:"user_id,omitempty"`
	SessionKey string `json:"session_key,omitempty"`
}

type projectTaskEventPayloadEvent struct {
	TaskID    string `json:"task_id"`
	EventID   string `json:"event_id,omitempty"`
	NodeRunID string `json:"node_run_id,omitempty"`
	Summary   string `json:"summary,omitempty"`
	RunID     string `json:"run_id,omitempty"`
	Reason    string `json:"reason"`
	// AskID 是 awaiting_user 事件对应的原问题号（Task-306）。
	AskID             string `json:"ask_id,omitempty"`
	ProjectGeneration int64  `json:"project_generation,omitempty"`
	Number            int    `json:"number"`
	Phase             string `json:"phase,omitempty"`
	Attempt           string `json:"attempt,omitempty"`
	At                string `json:"at,omitempty"`
	Version           string `json:"version,omitempty"`
}

type projectTaskEventPayload struct {
	Kind         string                         `json:"kind"`
	RootID       string                         `json:"root_id"`
	ProjectID    string                         `json:"project_id"`
	ContextKey   string                         `json:"context_key"`
	OwnerID      string                         `json:"owner_id"`
	NodeID       string                         `json:"node_id"`
	RootInstance string                         `json:"root_instance"`
	Revision     int64                          `json:"revision"`
	SessionKey   string                         `json:"session_key"`
	Target       projectTaskEventTarget         `json:"target"`
	Events       []projectTaskEventPayloadEvent `json:"events"`
}

type normalizedProjectTaskEventBatch struct {
	RootID    string
	RequestID string
	Target    projectTaskEventTarget
	Events    []projectTaskEventPayloadEvent
}

func projectTaskEventClientMessageID(requestID string) string {
	return projectTaskEventClientPrefix + requestID
}

func projectTaskEventEvidence(messageID string) string {
	return "event:" + messageID
}

// projectTaskEventRequestID 提取显式内部事件的原请求号。只有内部来源、时间线和
// 客户端号前缀同时成立才算内部事件；普通 POST 的 event/背景/旧消息不匹配。
func projectTaskEventRequestID(msg ProjectDialogMessage) (string, bool) {
	if msg.Origin != ProjectDialogOriginEvent || msg.Source != projectTaskEventSource ||
		msg.Timeline != projectTaskEventTimeline ||
		!strings.HasPrefix(msg.ClientMessageID, projectTaskEventClientPrefix) {
		return "", false
	}
	requestID := strings.TrimPrefix(msg.ClientMessageID, projectTaskEventClientPrefix)
	if requestID == "" || strings.TrimSpace(requestID) != requestID {
		return "", false
	}
	return requestID, true
}

func validateProjectTaskEventBinding(b ProjectContext, batchRoot string) error {
	ref := projectref.ProjectRef{
		ProjectID: b.ProjectID, NodeID: b.NodeID, RootID: b.RootID,
		RootInstance: b.RootInstance, Revision: b.Revision,
	}
	if b.RootID == "" || b.ProjectID == "" || b.ContextKey != ProjectMainContextKey ||
		b.OwnerID == "" || b.NodeID == "" || b.RootInstance == "" || b.Revision < 1 ||
		b.TaskID != "" || b.SessionKey == "" ||
		b.SessionKey != RouterSessionKeyForProjectContext(b.ProjectID, b.ContextKey) ||
		b.Ref != ref {
		return fmt.Errorf("%w: complete project main context binding required", ErrProjectInboxTargetMismatch)
	}
	if strings.TrimSpace(batchRoot) != b.RootID {
		return fmt.Errorf("%w: batch root %q differs from binding root %q",
			ErrProjectInboxTargetMismatch, batchRoot, b.RootID)
	}
	return nil
}

func normalizeProjectTaskEventBatch(batch TaskWakeBatch, rootID string) (normalizedProjectTaskEventBatch, error) {
	requestID := strings.TrimSpace(batch.RequestID)
	if requestID == "" {
		return normalizedProjectTaskEventBatch{}, fmt.Errorf("%w: request id required", ErrProjectInboxInvalid)
	}
	if len(batch.Events) == 0 {
		return normalizedProjectTaskEventBatch{}, fmt.Errorf("%w: task wake events required", ErrProjectInboxInvalid)
	}
	out := normalizedProjectTaskEventBatch{
		RootID: rootID, RequestID: requestID,
		Target: projectTaskEventTarget{
			UserID:     strings.TrimSpace(batch.UserID),
			SessionKey: strings.TrimSpace(batch.SessionKey),
		},
		Events: make([]projectTaskEventPayloadEvent, 0, len(batch.Events)),
	}
	for i, ev := range batch.Events {
		entry := projectTaskEventPayloadEvent{
			TaskID:  strings.TrimSpace(ev.TaskID),
			EventID: strings.TrimSpace(ev.EventID), NodeRunID: strings.TrimSpace(ev.NodeRunID), Summary: ev.Summary,
			RunID:  strings.TrimSpace(ev.RunID),
			Reason: strings.TrimSpace(ev.Reason),
			AskID:  strings.TrimSpace(ev.AskID), ProjectGeneration: ev.ProjectGeneration,
			Number: ev.Number,
			Phase:  ev.Phase, Attempt: ev.Attempt, At: ev.At, Version: ev.Version,
		}
		if ev.RootID != "" && ev.RootID != rootID {
			return normalizedProjectTaskEventBatch{}, ErrProjectInboxTargetMismatch
		}
		if entry.TaskID == "" || entry.Reason == "" || entry.Number < 0 {
			return normalizedProjectTaskEventBatch{}, fmt.Errorf(
				"%w: event %d requires task_id, reason and non-negative number", ErrProjectInboxInvalid, i)
		}
		out.Events = append(out.Events, entry)
	}
	return out, nil
}

func buildProjectTaskEventPayload(binding ProjectContext, batch normalizedProjectTaskEventBatch) (string, string, error) {
	payload := projectTaskEventPayload{
		Kind: projectTaskEventKind, RootID: binding.RootID, ProjectID: binding.ProjectID,
		ContextKey: binding.ContextKey, OwnerID: binding.OwnerID, NodeID: binding.NodeID,
		RootInstance: binding.RootInstance, Revision: binding.Revision,
		SessionKey: binding.SessionKey, Target: batch.Target, Events: batch.Events,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", "", fmt.Errorf("project dialog: marshal task event payload: %w", err)
	}
	if !strings.HasPrefix(string(raw), projectTaskEventPayloadPrefix) {
		return "", "", errors.New("project dialog: task event payload prefix drift")
	}
	return string(raw), projectTaskEventBody(batch.Events), nil
}

func parseProjectTaskEventPayload(raw string) (projectTaskEventPayload, error) {
	if !strings.HasPrefix(raw, projectTaskEventPayloadPrefix) {
		return projectTaskEventPayload{}, fmt.Errorf("%w: not a project task event payload", ErrProjectInboxTargetMismatch)
	}
	var payload projectTaskEventPayload
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return projectTaskEventPayload{}, fmt.Errorf("%w: decode task event payload: %v", ErrProjectInboxInvalid, err)
	}
	if payload.Kind != projectTaskEventKind || payload.RootID == "" || payload.ProjectID == "" ||
		payload.ContextKey != ProjectMainContextKey || payload.OwnerID == "" ||
		payload.NodeID == "" || payload.RootInstance == "" || payload.Revision < 1 ||
		payload.SessionKey == "" ||
		payload.SessionKey != RouterSessionKeyForProjectContext(payload.ProjectID, payload.ContextKey) ||
		len(payload.Events) == 0 {
		return projectTaskEventPayload{}, fmt.Errorf("%w: incomplete project task event payload", ErrProjectInboxTargetMismatch)
	}
	for i, ev := range payload.Events {
		if ev.TaskID == "" || strings.TrimSpace(ev.TaskID) != ev.TaskID ||
			ev.Reason == "" || strings.TrimSpace(ev.Reason) != ev.Reason ||
			strings.TrimSpace(ev.RunID) != ev.RunID || ev.Number < 0 {
			return projectTaskEventPayload{}, fmt.Errorf(
				"%w: invalid project task event payload entry %d", ErrProjectInboxTargetMismatch, i)
		}
	}
	return payload, nil
}

func projectTaskEventReceiptMatches(row projectInboxRow, msg ProjectDialogMessage) error {
	requestID, ok := projectTaskEventRequestID(msg)
	if !ok {
		return fmt.Errorf("%w: message is not an explicit internal task event", ErrProjectInboxTargetMismatch)
	}
	r := row.receipt
	if r.RequestID != requestID || r.RootID != msg.RootID || r.ProjectID != msg.ProjectID ||
		r.TaskID != "" || r.SessionKey == "" || row.body != msg.Body {
		return fmt.Errorf("%w: task event receipt %s does not match message %s",
			ErrProjectInboxTargetMismatch, requestID, msg.ID)
	}
	payload, err := parseProjectTaskEventPayload(row.payloadJSON)
	if err != nil {
		return err
	}
	if payload.RootID != msg.RootID || payload.ProjectID != msg.ProjectID ||
		payload.ContextKey != msg.ContextKey || payload.OwnerID != msg.OwnerID ||
		payload.SessionKey != r.SessionKey || payload.Revision != r.BindingVersion ||
		projectTaskEventBody(payload.Events) != msg.Body {
		return fmt.Errorf("%w: task event receipt %s payload target differs from message %s",
			ErrProjectInboxTargetMismatch, requestID, msg.ID)
	}
	return nil
}
