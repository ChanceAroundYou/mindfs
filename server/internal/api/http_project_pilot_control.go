package api

import (
	"context"
	"sync"

	"mindfs/server/internal/mindfs"
)

// Workspace callbacks are bound to the current profile and project instance.
// The token identifies a snapshot. It never grants permission by itself.
type PilotControl struct {
	mu        sync.Mutex
	Workspace func(context.Context, string) (ProjectWorkspace, error)
	Observe   func(context.Context, string) (ProjectWorkspace, error) // Does not initialize a workspace or adopt tasks.
	Snapshot  func(context.Context, mindfs.ProjectTaskRoute) (PilotSnapshot, error)
}
type PilotSnapshot struct {
	Token                string
	Active, AdapterReady bool
	Propose              func(context.Context, string) error
	Initialize           func(context.Context) error
}
