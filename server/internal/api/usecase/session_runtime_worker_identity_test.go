package usecase

import (
	"context"
	"strings"
	"testing"

	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

type runtimeWorkerRegistry struct {
	*runtimeTestRegistry
	active bool
}

func (r *runtimeWorkerRegistry) WorkerChannel(_ context.Context, id agentgw.CallerIdentity, owner string) (agentgw.CallerIdentity, func() bool) {
	if owner != "node" || id.SessionKey != "reused" || (id.TaskID != "" && id.TaskID != "task") {
		return id, nil
	}
	id.Role = agentgw.RoleWorker
	id.WorkerBound = true
	id.TaskID = "task"
	id.RunflowID = "run"
	id.RunflowNodeID = "node"
	return id, func() bool { return r.active }
}
func TestRuntimeWorkerTurnIdentity(t *testing.T) {
	owners := &fakeRuntimeOwners{owner: RuntimeOwner{OwnerID: "main", RootID: "root"}}
	registry := &runtimeWorkerRegistry{runtimeTestRegistry: &runtimeTestRegistry{cfg: RuntimeContextConfig{Registry: agentgw.NewCallerRegistry(), RuntimeOwners: owners}, userID: "u"}, active: true}
	s := &Service{Registry: registry, workerTurn: "node"}
	got := s.RuntimePreambleForSession("reused", "root", "", "claude")
	if !strings.Contains(got, "Owner: owner_id=main") || owners.last.RunflowID != "run" || owners.last.TaskID != "task" {
		t.Fatalf("reused worker lacks verified identity: %s; %+v", got, owners.last)
	}
	for _, tc := range []struct {
		session, task string
		active        bool
	}{{"reused", "", false}, {"other", "", true}, {"reused", "wrong", true}} {
		registry.active = tc.active
		owners.calls = 0
		got = s.RuntimePreambleForSession(tc.session, "root", tc.task, "claude")
		if owners.calls != 1 || !owners.last.ReportOnly || owners.last.TaskID != "" || !strings.Contains(got, "mindfs task message <task_id>") || strings.Contains(got, "role=chat") || strings.Contains(got, "task escalate") {
			t.Fatalf("unverified worker presented as active: %s", got)
		}
	}
	s.filesBoundary = &agenttypes.WorkerBoundary{}
	owners.calls = 0
	got = s.RuntimePreambleForSession("reused", "root", "", "claude")
	if owners.calls != 0 || strings.Contains(got, "mindfs ") {
		t.Fatalf("files boundary escaped: %s", got)
	}
}
func TestRuntimeRoleSkillGuidance(t *testing.T) {
	for _, tc := range []struct {
		role  agentgw.CallerRole
		skill string
	}{{agentgw.RoleChat, "mindfs-controller"}, {agentgw.RoleWorker, "mindfs-worker"}} {
		got := BuildRuntimePreamble(agentgw.CallerIdentity{Role: tc.role}, "", "", "")
		for _, want := range []string{"mindfs skill list", "mindfs skill show <name>", "mindfs skill show " + tc.skill} {
			if !strings.Contains(got, want) {
				t.Fatalf("missing %q: %s", want, got)
			}
		}
	}
}

func TestWorkerRuntimeScopeAcrossOpenAndRefresh(t *testing.T) {
	tokens := agentgw.NewCallerRegistry()
	r := &runtimeWorkerRegistry{runtimeTestRegistry: &runtimeTestRegistry{cfg: RuntimeContextConfig{Registry: tokens}, userID: "u"}, active: true}
	s := &Service{Registry: r, workerTurn: "node"}
	manager := session.NewManager(fs.NewRootInfo("root", "root", t.TempDir()))
	current := &session.Session{Key: "reused", Type: session.TypeChat, Model: "test"}
	token := s.openSessionCallerToken(current, manager, "claude", true)
	id, ok := tokens.Resolve(token)
	if !ok || id.RunflowNodeID != "node" || id.RunflowID != "run" || id.TaskID != "task" {
		t.Fatal("open must use the live task execution")
	}
	if tokenAfterCallerFlag(t, s.RuntimePreambleForSession(current.Key, "root", "", "claude")) != token {
		t.Fatal("preamble replaced open identity")
	}
	s.runtimePromptReceipt(current, manager, "claude")(true)
	if !s.HasLiveRuntimeToken(current.Key, "root", "", "claude") || s.needsRuntimeTokenRefresh(current, manager, true, false, "claude") {
		t.Fatal("did not acknowledge the verified execution")
	}
	for _, field := range []string{"run", "node", "unbound", "generation", "binding"} {
		old := id
		switch field {
		case "run":
			old.RunflowID = "previous"
		case "node":
			old.RunflowNodeID = "previous"
		case "unbound":
			old.WorkerBound = false
		case "generation":
			old.WorkerExecutionGen++
		case "binding":
			old.WorkerBindingVersion++
		}
		if sameCallerScope(old, id) {
			t.Errorf("reused previous %s", field)
		}
	}
	r.active = false
	fallback := s.openSessionCallerToken(current, manager, "claude", true)
	if report, ok := tokens.Resolve(fallback); !ok || !report.ReportOnly || report.TaskID != "" || report.Role != agentgw.RoleWorker {
		t.Fatal("reporting must survive the end of a Run without retaining task controls")
	}
	if _, ok := tokens.Resolve(token); ok {
		t.Fatal("old runtime identity must retire when execution is inactive")
	}
}
