package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"mindfs/internal/codexsync"
	"mindfs/server/internal/nodeinfo"
	"mindfs/server/internal/testutil"
)

func TestAgentFilesRelayRequiresIndependentSignedIdentity(t *testing.T) {
	h, _ := workflowRelayHandler(t)
	for _, tc := range []struct {
		name, token, instance string
		role                  nodeinfo.Role
		want                  int
	}{
		{"legacy token", "legacy-edge-token", "wsl-1", nodeinfo.RoleController, http.StatusUnauthorized},
		{"other identity", relayWorkerToken, "fn-1", nodeinfo.RoleController, http.StatusUnauthorized},
		{"non-controller", relayWorkerToken, "wsl-1", nodeinfo.RoleEdge, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h.NodeRole = tc.role
			req := signedRelayWorkflowRequest(t, http.MethodGet, "/api/control-sync/agent-files/manifest?instance_id="+tc.instance, tc.token, tc.instance, nil, nil)
			rec := httptest.NewRecorder()
			h.handleAgentFilesManifest(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status %d, want %d", rec.Code, tc.want)
			}
		})
	}
}

func TestAgentManifestRejectsMissingRootInstruction(t *testing.T) {
	root := t.TempDir()
	testutil.IsolateUserDirs(t, root)
	p, err := codexsync.ResolvePaths()
	if err != nil {
		t.Fatal(err)
	}
	if err = codexsync.MarkManagedReady(p); err != nil {
		t.Fatal(err)
	}
	h, _ := workflowRelayHandler(t)
	req := signedRelayWorkflowRequest(t, http.MethodGet, "/api/control-sync/agent-files/manifest?instance_id=wsl-1", relayWorkerToken, "wsl-1", nil, nil)
	rec := httptest.NewRecorder()
	h.handleAgentFilesManifest(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("empty manifest status %d", rec.Code)
	}
}
