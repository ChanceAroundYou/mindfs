package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func rebindPeerValidationFixture(t *testing.T, f *lcDialogActionFixture, rootID, nodeID, instance string) {
	t.Helper()
	root, err := f.svc.Roots.GetRoot(f.rootID)
	must(t, err, "read fixture root")
	root.ID = rootID
	f.svc.Roots = testRoots{root: root}
	f.rootID = rootID
	f.ref = lcRef(rootID, f.ref.ProjectID, instance)
	f.ref.NodeID = nodeID
	f.rs = f.svc.RouterServiceForRoot(rootID)
	if f.rs == nil {
		t.Fatal("router service unavailable after isolated rebind")
	}
	t.Cleanup(f.rs.Close)
	f.store = f.rs.taskStore()
	if f.store == nil {
		t.Fatal("task store unavailable after isolated rebind")
	}
	main, err := f.rs.EnsureProjectContext(context.Background(), EnsureProjectContextInput{RootID: rootID, Ref: f.ref, ContextKey: ProjectMainContextKey})
	if err != nil {
		t.Fatalf("ensure rebound main context: %v", err)
	}
	f.binds["main"] = main
}

// This test uses two independent temporary task stores and a local relay
// function. It exercises the project tool boundary without contacting a node.
func TestProjectRouterPeerValidationIsolatedTwoEnds(t *testing.T) {
	ctx := context.Background()
	const sharedProjectID = "same-project-name"
	target := newLCDialogActionFixture(t, sharedProjectID, nil)
	source := newLCDialogActionFixture(t, sharedProjectID, nil)
	rebindPeerValidationFixture(t, target, "target-root", "target-node", "target-instance")
	rebindPeerValidationFixture(t, source, "source-root", "source-node", "source-instance")
	if source.rootID == target.rootID || source.ref.ProjectID != target.ref.ProjectID {
		t.Fatalf("fixture identity source=%+v target=%+v", source.ref, target.ref)
	}
	sourceRoot, err := source.svc.Roots.GetRoot(source.rootID)
	must(t, err, "source root")
	sourceGrant := &ProjectDialogReadGrant{
		ActorID: "owner", ProjectID: source.ref.ProjectID, RootID: source.rootID,
		RootInstance: source.ref.RootInstance, Revision: source.ref.Revision,
		RootPath: sourceRoot.RootPath, Capability: lcVerifiedReadCap(),
	}
	source.svc.SetProjectDialogReadGrant(sourceGrant)
	source.svc.SetApprovalCreator(&recordingMindfsApprovalCreator{})
	source.svc.SetApprovalUserProvider(func() string { return "owner" })
	source.svc.ProjectTaskIntake = func(context.Context, ProjectContext, string, string, func() error) (string, error) {
		panic("peer task was routed to the source intake")
	}
	targetMain, ok, err := target.svc.ResolveProjectContext(ctx, target.rootID, target.ref.ProjectID, ProjectMainContextKey)
	if err != nil || !ok {
		t.Fatalf("target main binding ok=%t err=%v", ok, err)
	}
	otherRef := lcRef(target.rootID, "other-project", "ri-other-target")
	otherRef.NodeID = target.ref.NodeID
	if _, err := target.rs.EnsureProjectContext(ctx, EnsureProjectContextInput{RootID: target.rootID, Ref: otherRef, ContextKey: ProjectMainContextKey}); err != nil {
		t.Fatalf("ensure other target project: %v", err)
	}
	otherCfgBefore := target.svc.ProjectRouterConfig(otherRef)
	currentTargetMsg, _, err := target.svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{RootID: target.rootID, Ref: target.ref, Source: "workspace", Origin: ProjectDialogOriginUser, Timeline: "project-main", ClientMessageID: "target-current", Body: "current target round"})
	must(t, err, "post target current round")
	currentTargetTurn, err := target.svc.RunProjectDialogTurn(ctx, currentTargetMsg, 5*time.Second)
	must(t, err, "run target current round")
	targetCfgBefore := target.svc.ProjectRouterConfig(target.ref)
	sourceCfgBefore := source.svc.ProjectRouterConfig(source.ref)

	// The relay has an exact node+root route. Project names deliberately match;
	// the root ID is the discriminator and every request is checked on both ends.
	type receipt struct {
		RequestID, TargetRoot, TaskID string
		Replay                        bool
	}
	var receipts []receipt
	var statusCalls, createCalls, selectCalls int
	online := true
	mandateValid := true
	loseFirstReceipt := true
	source.svc.SetProjectPeerStatusReader(func(call context.Context, turn *ProjectContextTurn, node, root string, recheck func(context.Context) error) ([]byte, error) {
		statusCalls++
		if err := source.svc.ValidateProjectPeerSource(call, turn); err != nil {
			return nil, err
		}
		if err := recheck(call); err != nil {
			return nil, err
		}
		if node != target.ref.NodeID || root != target.rootID {
			return nil, fmt.Errorf("unbound status destination %s/%s", node, root)
		}
		if !online {
			return nil, errors.New("simulated peer offline")
		}
		if !mandateValid {
			return nil, errors.New("simulated read mandate expired")
		}
		return []byte(fmt.Sprintf(`{"target_project":%q,"target_root":%q,"source_project":%q}`, target.ref.ProjectID, target.rootID, source.ref.ProjectID)), nil
	})
	source.svc.SetProjectPeerWriter(func(call context.Context, turn *ProjectContextTurn, node, root string, write ProjectPeerWrite, recheck func(context.Context) error) ([]byte, error) {
		if err := recheck(call); err != nil {
			return nil, err
		}
		if node != target.ref.NodeID || root != target.rootID {
			return nil, fmt.Errorf("unbound write destination %s/%s", node, root)
		}
		if !online {
			return nil, errors.New("simulated peer offline")
		}
		if !mandateValid {
			return nil, errors.New("simulated write mandate expired")
		}
		switch write.Action() {
		case "project.router.create_task":
			createCalls++
			messageID := strings.TrimPrefix(turn.TurnID, "dialog:")
			if write.RequestID == "" || write.RequestID != messageID || write.Input == "" {
				return nil, fmt.Errorf("request identity mismatch turn=%s write=%+v", turn.TurnID, write)
			}
			intakeCtx := context.WithValue(call, projectTaskSplitKey{}, ProjectTaskSplit{MessageID: write.RequestID, Sequence: write.Sequence, Goal: write.Goal})
			detail, replay, _, createErr := target.svc.CreateProjectTaskOnce(intakeCtx, CreateTaskInput{RootID: target.rootID, Name: write.Name, Input: write.Input})
			if createErr != nil {
				return nil, createErr
			}
			receipts = append(receipts, receipt{RequestID: write.RequestID, TargetRoot: target.rootID, TaskID: detail.Task.ID, Replay: replay})
			if loseFirstReceipt {
				loseFirstReceipt = false
				return nil, errors.New("simulated relay receipt lost after target commit")
			}
			return []byte(fmt.Sprintf(`{"request_id":%q,"target_root":%q,"task_id":%q,"replay":%t}`, write.RequestID, target.rootID, detail.Task.ID, replay)), nil
		case "project.router.select":
			selectCalls++
			if err := target.svc.SelectProjectRouter(ctx, targetMain, write.Agent, write.Model); err != nil {
				return nil, err
			}
			return []byte(fmt.Sprintf(`{"target_project":%q,"target_root":%q,"agent":%q,"model":%q}`, target.ref.ProjectID, target.rootID, write.Agent, write.Model)), nil
		default:
			return nil, errors.New("invalid peer action")
		}
	})

	var replayCreate, statusResult, offlineReplayErr string
	var currentSelect string
	var staleHandler func(context.Context, json.RawMessage) (string, error)
	source.agent.run = func(call context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		byName := map[string]RouterToolSpec{}
		for _, tool := range req.Tools {
			byName[tool.Name] = tool
		}
		if byName["project_peer_status"].Handler == nil || byName["project_peer_create_task"].Handler == nil || byName["project_peer_select"].Handler == nil {
			return RouterAgentResult{}, errors.New("peer tool missing from source turn")
		}
		statusResult, err = byName["project_peer_status"].Handler(call, []byte(fmt.Sprintf(`{"node":%q,"root":%q}`, target.ref.NodeID, target.rootID)))
		if err != nil {
			return RouterAgentResult{}, err
		}
		args := []byte(fmt.Sprintf(`{"node":%q,"root":%q,"task_seq":4,"name":"replayed card"}`, target.ref.NodeID, target.rootID))
		_, firstErr := byName["project_peer_create_task"].Handler(call, args)
		if firstErr == nil || !strings.Contains(firstErr.Error(), "receipt lost") {
			return RouterAgentResult{}, fmt.Errorf("expected lost receipt, got %v", firstErr)
		}
		online = false
		_, offlineErr := byName["project_peer_create_task"].Handler(call, args)
		if offlineErr == nil || !strings.Contains(offlineErr.Error(), "offline") {
			return RouterAgentResult{}, fmt.Errorf("expected disconnected relay, got %v", offlineErr)
		}
		offlineReplayErr = offlineErr.Error()
		online = true // reconnection reuses the exact source request and target route
		replayCreate, err = byName["project_peer_create_task"].Handler(call, args)
		if err != nil {
			return RouterAgentResult{}, err
		}
		currentSelect, err = byName["project_peer_select"].Handler(call, []byte(fmt.Sprintf(`{"node":%q,"root":%q,"agent":"codex","model":"peer-test"}`, target.ref.NodeID, target.rootID)))
		if err != nil {
			return RouterAgentResult{}, err
		}
		staleHandler = byName["project_peer_create_task"].Handler
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "validated"}, nil
	}
	msg, _, err := source.svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{RootID: source.rootID, Ref: source.ref, Source: "workspace", Origin: ProjectDialogOriginUser, Timeline: "project-main", ClientMessageID: "peer-validation", Body: "Create a replay-safe task on the peer, then select its next-turn model."})
	must(t, err, "post source request")
	turn, err := source.svc.RunProjectDialogTurn(ctx, msg, 5*time.Second)
	must(t, err, "run source turn")

	if !strings.Contains(statusResult, fmt.Sprintf(`"target_root":%q`, target.rootID)) || !strings.Contains(statusResult, fmt.Sprintf(`"source_project":%q`, source.ref.ProjectID)) {
		t.Fatalf("status did not report exact project/root pair: %s", statusResult)
	}
	if len(receipts) != 2 || receipts[0].RequestID != msg.ID || receipts[1].RequestID != msg.ID || receipts[0].TargetRoot != target.rootID || receipts[1].TargetRoot != target.rootID || receipts[0].TaskID != receipts[1].TaskID || receipts[0].Replay || !receipts[1].Replay {
		t.Fatalf("replay receipts not paired: msg=%s receipts=%+v", msg.ID, receipts)
	}
	if !strings.Contains(offlineReplayErr, "offline") {
		t.Fatalf("offline replay evidence missing: %q", offlineReplayErr)
	}
	if !strings.Contains(replayCreate, fmt.Sprintf(`"request_id":%q`, msg.ID)) || !strings.Contains(replayCreate, fmt.Sprintf(`"target_root":%q`, target.rootID)) || !strings.Contains(replayCreate, `"replay":true`) {
		t.Fatalf("replayed response not bound to request and target: %s", replayCreate)
	}
	var targetCount int
	must(t, target.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE root_id=? AND name=?`, target.rootID, "replayed card").Scan(&targetCount), "target count")
	var sourceCount int
	must(t, source.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE root_id=? AND name=?`, source.rootID, "replayed card").Scan(&sourceCount), "source count")
	if targetCount != 1 || sourceCount != 0 || createCalls != 2 {
		t.Fatalf("task effects target=%d source=%d calls=%d", targetCount, sourceCount, createCalls)
	}
	if turn.Session.Agent != sourceCfgBefore.Agent || turn.Session.Model != sourceCfgBefore.Model {
		t.Fatalf("peer selection affected source turn: %+v baseline=%+v", turn.Session, sourceCfgBefore)
	}
	if currentSelect == "" || !strings.Contains(currentSelect, target.rootID) {
		t.Fatalf("select receipt: %s", currentSelect)
	}
	if got := target.svc.ProjectRouterConfig(target.ref); got.Agent != "codex" || got.Model != "peer-test" {
		t.Fatalf("target selection not stored: %+v", got)
	}
	if got := target.svc.ProjectRouterConfig(otherRef); got.Agent != otherCfgBefore.Agent || got.Model != otherCfgBefore.Model {
		t.Fatalf("selection crossed project: before=%+v after=%+v", otherCfgBefore, got)
	}
	if currentTargetTurn.Session.Agent != targetCfgBefore.Agent || currentTargetTurn.Session.Model != targetCfgBefore.Model {
		t.Fatalf("selection changed already-started target round: got=%+v baseline=%+v", currentTargetTurn.Session, targetCfgBefore)
	}
	nextTargetMsg, _, err := target.svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{RootID: target.rootID, Ref: target.ref, Source: "workspace", Origin: ProjectDialogOriginUser, Timeline: "project-main", ClientMessageID: "target-next", Body: "next target round"})
	must(t, err, "post target next round")
	nextTargetTurn, err := target.svc.RunProjectDialogTurn(ctx, nextTargetMsg, 5*time.Second)
	must(t, err, "run target next round")
	if nextTargetTurn.Session.Agent != "codex" || nextTargetTurn.Session.Model != "peer-test" {
		t.Fatalf("target next round missed selection: %+v", nextTargetTurn.Session)
	}
	if _, err := staleHandler(ctx, []byte(fmt.Sprintf(`{"node":%q,"root":%q,"task_seq":4,"name":"replayed card"}`, target.ref.NodeID, target.rootID))); !errors.Is(err, ErrProjectContextTurnInactive) {
		t.Fatalf("completed source turn accepted replay: %v", err)
	}

	// Reject ambiguous/unmapped roots, expired mandates, and offline peers before
	// write dispatch. Reuse the source service so turn validation remains genuine.
	beforeStatus, beforeCreate, beforeSelect := statusCalls, createCalls, selectCalls
	beforeTargetCount, beforeSourceCount := targetCount, sourceCount
	for _, tc := range []struct {
		name, root                     string
		offline, revoked, revokeSource bool
	}{
		{name: "ambiguous same-name project root", root: "unmapped-root"},
		{name: "expired mandate", root: target.rootID, revoked: true},
		{name: "offline peer", root: target.rootID, offline: true},
		{name: "source read grant revoked", root: target.rootID, revokeSource: true},
	} {
		online, mandateValid = !tc.offline, !tc.revoked
		source.agent.run = func(call context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
			if tc.revokeSource {
				source.svc.SetProjectDialogReadGrant(nil)
			}
			for _, tool := range req.Tools {
				var raw []byte
				switch tool.Name {
				case "project_peer_status":
					raw = []byte(fmt.Sprintf(`{"node":%q,"root":%q}`, target.ref.NodeID, tc.root))
				case "project_peer_create_task":
					raw = []byte(fmt.Sprintf(`{"node":%q,"root":%q,"task_seq":9,"name":"must not create"}`, target.ref.NodeID, tc.root))
				case "project_peer_select":
					raw = []byte(fmt.Sprintf(`{"node":%q,"root":%q,"agent":"codex","model":"must not select"}`, target.ref.NodeID, tc.root))
				default:
					continue
				}
				if _, toolErr := tool.Handler(call, raw); toolErr == nil {
					return RouterAgentResult{}, fmt.Errorf("%s accepted %s", tc.name, tool.Name)
				}
			}
			if tc.revokeSource {
				source.svc.SetProjectDialogReadGrant(sourceGrant)
			}
			return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "rejected"}, nil
		}
		m, _, postErr := source.svc.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{RootID: source.rootID, Ref: source.ref, Source: "workspace", Origin: ProjectDialogOriginUser, Timeline: "project-main", ClientMessageID: "reject-" + tc.name, Body: "attempt peer operation"})
		must(t, postErr, "post rejected request")
		if _, runErr := source.svc.RunProjectDialogTurn(ctx, m, 5*time.Second); runErr != nil {
			t.Fatalf("%s run: %v", tc.name, runErr)
		}
		var count int
		must(t, target.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE root_id=? AND name=?`, target.rootID, "must not create").Scan(&count), "rejected target count")
		if count != 0 {
			t.Fatalf("%s mutated target: %d", tc.name, count)
		}
	}
	online, mandateValid = true, true
	if createCalls != beforeCreate || selectCalls != beforeSelect {
		t.Fatalf("refusal paths dispatched writes create=%d/%d select=%d/%d status attempts=%d->%d", createCalls, beforeCreate, selectCalls, beforeSelect, beforeStatus, statusCalls)
	}
	if beforeTargetCount != 1 || beforeSourceCount != 0 {
		t.Fatalf("unexpected baseline counts %d/%d", beforeTargetCount, beforeSourceCount)
	}
}
