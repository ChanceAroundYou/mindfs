package api

import (
	"context"

	"sync"
	"time"

	"mindfs/server/internal/kanban"
)

// Every profile can chat. Only the primary profile receives task control callbacks.
// The token identifies a snapshot. It never grants permission by itself.
type PilotControl struct {
	mu        sync.Mutex
	Workspace func(context.Context, string) (ProjectWorkspace, error)
	Snapshot  func(context.Context, kanban.ProjectTaskRoute) (PilotSnapshot, error)
}
type PilotSnapshot struct {
	Token                string
	Generation           int64
	ReadExpiresAt        time.Time
	ReadReason           string
	ReadRenewable        bool
	Active, AdapterReady bool
	Propose              func(context.Context, string) error
	Initialize           func(context.Context) error
	IssueRead            func(context.Context) error
}
