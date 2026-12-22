package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

func gatewayActionStatusError(body []byte) error {
	var payload struct {
		ActionStatus string `json:"action_status"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil
	}
	switch strings.TrimSpace(payload.ActionStatus) {
	case "warn_confirm", "escalated", "pending_approval", "rejected", "fail_closed", "timeout":
	default:
		return nil
	}
	return gatewayErrorFrom(http.StatusOK, body)
}

func gatewayErrorFrom(status int, body []byte) error {
	var payload struct {
		Error        string          `json:"error"`
		Code         string          `json:"code"`
		Message      string          `json:"message"`
		ActionStatus string          `json:"action_status"`
		EventID      string          `json:"event_id"`
		ApprovalID   string          `json:"approval_id"`
		Issues       json.RawMessage `json:"issues"`
	}
	_ = json.Unmarshal(body, &payload)

	gw := &agentGatewayError{
		Status:     status,
		Action:     strings.TrimSpace(payload.ActionStatus),
		Code:       strings.TrimSpace(payload.Code),
		Message:    strings.TrimSpace(payload.Message),
		EventID:    strings.TrimSpace(payload.EventID),
		ApprovalID: strings.TrimSpace(payload.ApprovalID),
		Issues:     payload.Issues,
		Body:       append(json.RawMessage{}, body...),
	}
	if status == http.StatusUnauthorized && strings.TrimSpace(payload.Error) == "caller_token_expired" {
		gw.Message = strings.TrimSpace(payload.Error)
		gw.ExitCode = exitRuntime
		return gw
	}
	switch gw.Action {
	case "warn_confirm":
		gw.ExitCode = exitWorkerConfirm
	case "escalated":
		gw.ExitCode = exitEscalated
	case "pending_approval":
		gw.ExitCode = exitApprovalPend
	case "rejected", "fail_closed", "timeout":
		gw.ExitCode = exitDenied
	default:
		gw.ExitCode = exitRuntime
	}
	if gw.Message == "" {
		gw.Message = strings.TrimSpace(payload.Error)
	}
	return gw
}

func exitCodeForError(err error) int {
	if err == nil {
		return exitOK
	}
	var gw *agentGatewayError
	if errors.As(err, &gw) {
		return gw.ExitCode
	}
	var usage *agentUsageError
	if errors.As(err, &usage) {
		return exitUsage
	}
	return exitRuntime
}
