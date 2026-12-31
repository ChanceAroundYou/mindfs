package types

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"slices"
	"strings"
)

const maxWorkerFile = 2 << 20

func validateWorkerFiles(b *WorkerBoundary) error {
	if len(b.Files) == 0 {
		return nil
	}
	if b.Duty != WorkerDutyWrite || b.Approval == nil {
		return ErrWorkerBoundaryInvalid
	}
	b.Files = slices.Clone(b.Files)
	return ValidateWorkerFiles(b.Files)
}

// ValidateWorkerFiles rejects invalid scopes before a workflow asks for approval.
func ValidateWorkerFiles(files []string) error {
	if len(files) == 0 || len(files) > 128 {
		return ErrWorkerBoundaryInvalid
	}
	for _, path := range files {
		if !fs.ValidPath(path) || strings.ContainsAny(path, "\\:\x00") || strings.TrimSpace(path) != path {
			return ErrWorkerWorkspaceOutside
		}
		for _, part := range strings.Split(path, "/") {
			if strings.HasPrefix(part, ".") {
				return ErrWorkerWorkspaceOutside
			}
		}
	}
	return nil
}

// FileTools is the only write-capable worker surface. Each handler checks
// the lease itself, including callbacks received after the model was closed.
func (l *WorkerLease) FileTools() ([]ToolSpec, *ToolPolicy) {
	none := ""
	policy := &ToolPolicy{BuiltinTools: &none, DenyByDefault: true}
	tools := []ToolSpec{}
	for _, write := range []bool{false, true} {
		name, desc := "worker_read", "Read one authorized text file."
		props := map[string]any{"path": map[string]any{"type": "string", "enum": slices.Clone(l.delegation.boundary.Files)}}
		required := []string{"path"}
		if write {
			name, desc = "worker_write", "Publish one authorized text file after approval."
			props["content"] = map[string]any{"type": "string"}
			required = append(required, "content")
		}
		policy.AllowedTools = append(policy.AllowedTools, RouterToolPrefix+name)
		tools = append(tools, ToolSpec{Name: name, Description: desc, InputSchema: map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}, Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			if err := l.CheckActive(); err != nil {
				return "", err
			}
			var op struct {
				Path    string
				Content *string
			}
			if json.Unmarshal(raw, &op) != nil || !slices.Contains(l.delegation.boundary.Files, op.Path) {
				return "", ErrWorkerWorkspaceOutside
			}
			if write {
				if op.Content == nil || len(*op.Content) > maxWorkerFile {
					return "", errors.New("worker file content missing or too large")
				}
				if err := l.AuthorizeWrite(ctx, op.Path, name); err != nil {
					return "", err
				}
			} else {
				op.Content = nil
			}
			return l.fileOperation(ctx, op.Path, op.Content)
		}})
	}
	if l.delegation.boundary.ResourceHandler != nil && l.duty == WorkerDutyWrite {
		tools = append(tools, l.resourceTool())
		policy.AllowedTools = append(policy.AllowedTools, RouterToolPrefix+"worker_resource")
	}
	return tools, policy
}
