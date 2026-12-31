package types

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
)

// WorkerResourceOperation contains no caller identity: the gateway must bind
// identity to the managed session and recheck its ledger on every operation.
type WorkerResourceOperation struct {
	Action      string  `json:"action"`
	Check       string  `json:"check,omitempty"`
	RequestID   string  `json:"request_id,omitempty"`
	OperationID string  `json:"operation_id,omitempty"`
	ProjectID   string  `json:"project_id,omitempty"`
	Directory   string  `json:"directory,omitempty"`
	Mode        string  `json:"mode,omitempty"`
	Purpose     string  `json:"purpose,omitempty"`
	Path        string  `json:"path,omitempty"`
	Version     string  `json:"version,omitempty"`
	Content     *string `json:"content,omitempty"`
}

// The gateway must enforce authorization, revocation and writer coordination
// at the actual file operation, including the publication point of writes.
type WorkerResourceHandler func(context.Context, WorkerResourceOperation) (string, error)

type workerResourcePublishKey struct{}

// PublishWorkerResource serializes publication with lease revocation/release.
// The gateway must additionally serialize its durable grant and stop checks.
func PublishWorkerResource(ctx context.Context, publish func() error) error {
	f, ok := ctx.Value(workerResourcePublishKey{}).(func(func() error) error)
	if !ok || publish == nil {
		return ErrWorkerBoundaryInvalid
	}
	return f(publish)
}

func (l *WorkerLease) resourceTool() ToolSpec {
	props := map[string]any{}
	for _, name := range []string{"action", "check", "request_id", "operation_id", "project_id", "directory", "mode", "purpose", "path", "version", "content"} {
		props[name] = map[string]any{"type": "string"}
	}
	return ToolSpec{Name: "worker_resource", Description: "Request uses project_id, directory (relative to project), mode (read or write), purpose. Status uses request_id and optionally operation_id. Read uses request_id and path (relative to approved directory), returning content and version. Check uses request_id, path, version and check (wc -w, wc -c, git hash-object or git diff --check) on a single isolated read-only snapshot. Write uses request_id, path, content, the version from read, and a unique operation_id. Check status with that operation_id if the outcome is unknown.",
		InputSchema: map[string]any{"type": "object", "properties": props, "required": []string{"action"}, "additionalProperties": false},
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			if err := l.CheckActive(); err != nil {
				return "", err
			}
			var op WorkerResourceOperation
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.DisallowUnknownFields()
			if dec.Decode(&op) != nil || dec.Decode(new(any)) != io.EOF || !validWorkerResourceOperation(op) {
				return "", ErrWorkerBoundaryInvalid
			}
			ctx = context.WithValue(ctx, workerResourcePublishKey{}, func(publish func() error) error {
				l.gate.mu.Lock()
				defer l.gate.mu.Unlock()
				if l.released || l.delegation.revoked || !l.writer {
					return ErrWorkerBoundaryRevoked
				}
				return publish()
			})
			result, err := l.delegation.boundary.ResourceHandler(ctx, op)
			if err != nil {
				return "", err
			}
			if err := l.CheckActive(); err != nil {
				return "", err
			}
			return result, nil
		}}
}

func validWorkerResourceOperation(op WorkerResourceOperation) bool {
	clean := func(s string) bool { return s != "" && strings.TrimSpace(s) == s && !strings.ContainsRune(s, '\x00') }
	if op.Action != "check" && op.Check != "" {
		return false
	}
	switch op.Action {
	case "request":
		return clean(op.ProjectID) && clean(op.Purpose) && len(op.Purpose) <= 1024 && (op.Mode == "read" || op.Mode == "write") && ValidateWorkerFiles([]string{op.Directory}) == nil && op.RequestID == "" && op.OperationID == "" && op.Path == "" && op.Version == "" && op.Content == nil
	case "status":
		return clean(op.RequestID) && (op.OperationID == "" || clean(op.OperationID) && len(op.OperationID) <= 128) && op.ProjectID == "" && op.Directory == "" && op.Mode == "" && op.Purpose == "" && op.Path == "" && op.Version == "" && op.Content == nil
	case "read", "write", "check":
		if !clean(op.RequestID) || ValidateWorkerFiles([]string{op.Path}) != nil || op.ProjectID != "" || op.Directory != "" || op.Mode != "" || op.Purpose != "" {
			return false
		}
		if op.Action == "check" {
			return op.Content == nil && op.OperationID == "" && len(op.Version) == 64 && clean(op.Check) && len(op.Check) <= 32
		}
		if op.Action == "read" {
			return op.Content == nil && op.Version == "" && op.OperationID == ""
		}
		return clean(op.OperationID) && len(op.OperationID) <= 128 && op.Content != nil && len(*op.Content) <= maxWorkerFile && len(op.Version) == 64
	default:
		return false
	}
}
