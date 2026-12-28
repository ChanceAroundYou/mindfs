package app

import "testing"

func TestProjectWorkspaceRejectsMissingRoot(t *testing.T) {
	useLCGrantCapabilityProvider(t)
	f := newLCGrantFixture(t)
	ctx := prmNewCtx(t)
	_, ws := prmBuildWorkspace(t, ctx, f.shared)
	if _, err := ws.ProjectPilotControl.Workspace(ctx, "missing"); err == nil {
		t.Fatal("unknown root accepted")
	}
}
