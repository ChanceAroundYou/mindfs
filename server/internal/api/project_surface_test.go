//go:build !windows

package api

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"strings"
	"testing"

	"mindfs/internal/agentskills"
	"mindfs/server/internal/mindfs"
)

// Enable optional production paths without a provider, network or a live account.
type fullProjectModel struct{ projectApprovalModelFunc }

func (fullProjectModel) ProjectCompactEnabled(string) bool { return true }

type projectSurfaceReader struct{}

func (projectSurfaceReader) ReadSessionBlocks(context.Context, string, string) ([]mindfs.RouterTranscriptBlock, error) {
	return nil, nil
}

func bindOptionalOwnerTools(svc *mindfs.Service) {
	svc.SetRouterTranscriptReader(projectSurfaceReader{})
	svc.SetProjectPeerStatusReader(func(context.Context, *mindfs.ProjectContextTurn, string, string, func(context.Context) error) ([]byte, error) {
		return nil, nil
	})
	svc.SetProjectPeerWriter(func(context.Context, *mindfs.ProjectContextTurn, string, string, mindfs.ProjectPeerWrite, func(context.Context) error) ([]byte, error) {
		return nil, nil
	})
}

// Pin what survives filtering and reaches the project turn. The legacy task
// registry cannot catch a missing owner handler or a changed tool class.
func checkOwnerSurface(t *testing.T, req mindfs.RouterAgentRequest) {
	t.Helper()
	data, err := os.ReadFile("../mindfs/testdata/project_router_surface.json")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]mindfs.RouterToolClass{}
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatal(err)
	}
	got := map[string]mindfs.RouterToolClass{}
	for _, spec := range req.Tools {
		got[spec.Name] = spec.Class
		if spec.Handler == nil || spec.InputSchema["type"] != "object" {
			t.Errorf("invalid project binding %s", spec.Name)
		}
		props, _ := spec.InputSchema["properties"].(map[string]any)
		switch spec.Name {
		case "project_tasks":
			if _, required := spec.InputSchema["required"]; required || props["task"] == nil || props["progress"] == nil {
				t.Errorf("list and single-card selectors drifted: %v", spec.InputSchema)
			}
		case "project_control_run":
			control, _ := props["control"].(map[string]any)
			nested, _ := control["properties"].(map[string]any)
			for _, key := range []string{"mode", "revision", "reason", "ask_id", "answers", "node_id", "profile", "graph"} {
				if props["run_id"] == nil || nested[key] == nil || props[key] != nil {
					t.Errorf("expected run_id and nested control.%s", key)
				}
			}
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("project owner surface drift: got %v, want %v", got, want)
	}
	raw, err := agentskills.Get("mindfs-project-router")
	_, body, ok := strings.Cut(raw, "\n---\n")
	if err != nil || !ok || strings.Count(req.DeveloperInstructions, strings.TrimSpace(body)) != 1 || strings.Contains(req.DeveloperInstructions, "MINDFS_RUNTIME") {
		t.Fatal("project turn must receive its role skill exactly once without a CLI preamble")
	}
}
