package app

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/mindfs"
	"mindfs/server/internal/session"
)

// 1bc 跨节点生产调用链：请求经源端 NewHTTPHandler 授权后由
// agentgw.Router.DoNodeHeaders 转发到目标端真实处理器，目标端生产装配的
// TargetGate 在真实启动入口前消费许可并统计启动次数。
func TestLCCrossNodeForwardStartsOnceAndRefusesReplay(t *testing.T) {
	f := newLifecycleCrossNodeFixture(t)
	if f.targetHandler.LifecycleTargetGate == nil {
		t.Fatal("target NewHTTPHandler did not wire LifecycleTargetGate")
	}
	rec := f.start("act-valid")
	if rec.Code != http.StatusOK {
		t.Fatalf("valid start status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	got, ok := f.findRecord("act-valid")
	if !ok {
		t.Fatal("grant record act-valid not found")
	}
	if f.targetLaunchCount() != 1 || got.LaunchCount != 1 || got.State != actionclass.GrantInFlight || !got.LaunchAttempted {
		t.Fatalf("after valid start: count=%d state=%s attempted=%v", got.LaunchCount, got.State, got.LaunchAttempted)
	}
	if got.ActorID != "acct-1" || got.ActorRole != string(actionclass.RoleChat) {
		t.Fatalf("grant actor bound to %q/%q, want managed caller acct-1/chat (user query ignored)", got.ActorID, got.ActorRole)
	}
	if got.TaskID != f.taskB || got.ProjectID != f.refB.ProjectID || got.TargetNode != "worker1" ||
		got.RootID != f.rootB.ID || got.DecisionVersion != 1 || got.MandateGeneration != 1 {
		t.Fatalf("grant target/version binding mismatch: %+v", got)
	}
	if got.ExecutionInstance != "inst-worker1" || got.ConnectionID == "" || got.ConnectionID == "conn:home->worker1@inst-worker1" {
		t.Fatalf("grant connection/instance = %q/%q", got.ConnectionID, got.ExecutionInstance)
	}
	if got.ParamsDigest == "" || len(got.Scopes) != 1 || got.Scopes[0] != actionclass.ScopeCrossNode {
		t.Fatalf("grant params/scopes = %q/%v", got.ParamsDigest, got.Scopes)
	}

	replay := f.start("act-valid")
	if replay.Code < 400 {
		t.Fatalf("replay status = %d, want 4xx: %s", replay.Code, replay.Body.String())
	}
	if after, ok := f.findRecord("act-valid"); !ok || after.LaunchCount != 1 {
		t.Fatalf("replay launched again: ok=%v count=%d", ok, after.LaunchCount)
	}

	// 伪造许可：无节点令牌 401；带令牌但未登记许可 409；均不能新增启动。
	permitJSON, _ := json.Marshal(actionclass.ExecutionPermit{
		PermitID: "forged", ActionID: "act-valid", Granted: true, TargetNode: "worker1",
		ExecutionInstance: "inst-worker1", ConnectionID: "conn:home->worker1@inst-worker1",
		MandateGeneration: 1, DecisionVersion: 1,
	})
	startPath := "/api/tasks/" + f.taskB + "/start?root=" + f.rootB.ID
	forgedNoToken := f.targetRequest(http.MethodPost, startPath, `{"root_id":"`+f.rootB.ID+`"}`, map[string]string{
		"X-MindFS-Origin-Node":      "home",
		"X-MindFS-Execution-Permit": string(permitJSON),
	})
	if forgedNoToken.Code != http.StatusUnauthorized {
		t.Fatalf("forged permit without node token status = %d, want 401", forgedNoToken.Code)
	}
	forgedToken := f.targetRequest(http.MethodPost, startPath, `{"root_id":"`+f.rootB.ID+`"}`, map[string]string{
		"X-MindFS-Node-Token":       f.nodeToken,
		"X-MindFS-Origin-Node":      "home",
		"X-MindFS-Execution-Permit": `{"permit_id":"forged-2","action_id":"act-none","granted":true,"target_node":"worker1","execution_instance":"inst-worker1","connection_id":"conn:home->worker1@inst-worker1","mandate_generation":1,"decision_version":1}`,
	})
	if forgedToken.Code < 400 {
		t.Fatalf("unregistered permit with node token status = %d, want 4xx", forgedToken.Code)
	}
	if after, ok := f.findRecord("act-valid"); !ok || after.LaunchCount != 1 {
		t.Fatalf("forged permit launched: ok=%v count=%d", ok, after.LaunchCount)
	}
}

func TestLCCrossNodeForwardPreStartWithoutNewLaunch(t *testing.T) {
	cases := []struct {
		name       string
		wantStatus int
		prepare    func(f *lifecycleCrossNodeFixture, actionID string) error
	}{
		{
			name: "revoke", wantStatus: http.StatusForbidden,
			prepare: func(f *lifecycleCrossNodeFixture, _ string) error {
				_, err := f.owners.RevokeWorkMandate(f.refB.ProjectID, "acct-1", string(actionclass.RoleChat), "", "sess-chat")
				return err
			},
		},
		{
			name: "expire", wantStatus: http.StatusForbidden,
			prepare: func(f *lifecycleCrossNodeFixture, _ string) error {
				_, err := f.owners.GrantWorkMandate(f.projects, f.refB, controlsync.ProjectMandate{
					ActorID: "acct-1", Role: string(actionclass.RoleChat), SessionKey: "sess-chat",
					Generation: 2, DecisionVersion: 1, Scopes: []string{actionclass.ScopeCrossNode},
					ExpiresAt: time.Now().UTC().Add(-time.Minute),
				})
				return err
			},
		},
		{
			name: "stop", wantStatus: http.StatusForbidden,
			prepare: func(f *lifecycleCrossNodeFixture, actionID string) error {
				_, err := f.ownB.RequestProjectStop(f.ctx, f.refB, mindfs.ProjectStopRequest{
					RequestID: "stop-" + actionID, ActionID: actionID,
					TargetNodeID: "worker1", TargetRootID: f.rootB.ID, Reachable: true,
				})
				return err
			},
		},
		{
			name: "stop-gate", wantStatus: http.StatusConflict,
			prepare: func(f *lifecycleCrossNodeFixture, actionID string) error {
				_, err := f.targetHandler.LifecycleTargetGate.Stop(f.ctx, actionID, "stop first")
				return err
			},
		},
		{
			name: "cancel-first", wantStatus: http.StatusConflict,
			prepare: func(f *lifecycleCrossNodeFixture, actionID string) error {
				_, err := f.targetHandler.LifecycleTargetGate.Cancel(f.ctx, f.taskB, actionID, "cancel first")
				return err
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newLifecycleCrossNodeFixture(t)
			actionID := "act-" + tc.name
			invoked := false
			f.setBeforeStart(func(gotID string) error {
				invoked = true
				if gotID != actionID {
					return errors.New("hook action id mismatch: " + gotID)
				}
				return tc.prepare(f, gotID)
			})
			rec := f.start(actionID)
			if !invoked {
				t.Fatal("target start hook was not invoked; request did not reach real target entry")
			}
			if err := f.takeHookErr(); err != nil {
				t.Fatalf("%s hook: %v", tc.name, err)
			}
			if rec.Code != tc.wantStatus {
				t.Fatalf("%s status = %d, want %d: %s", tc.name, rec.Code, tc.wantStatus, rec.Body.String())
			}
			got, ok := f.findRecord(actionID)
			if !ok {
				t.Fatalf("%s grant record missing", tc.name)
			}
			if f.targetLaunchCount() != 0 || got.LaunchCount != 0 || got.LaunchAttempted || got.State == actionclass.GrantInFlight {
				t.Fatalf("%s launched despite invalidation: count=%d attempted=%v state=%s", tc.name, got.LaunchCount, got.LaunchAttempted, got.State)
			}
		})
	}
}

// run-now 与 start 同属任务启动入口，也必须经同一许可消费链路。
func TestLCCrossNodeForwardRunNowEntry(t *testing.T) {
	f := newLifecycleCrossNodeFixture(t)
	rec := f.startVerb("act-run-now", "run-now")
	if rec.Code != http.StatusOK {
		t.Fatalf("run-now status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	got, ok := f.findRecord("act-run-now")
	if !ok {
		t.Fatal("grant record act-run-now not found")
	}
	if f.targetLaunchCount() != 1 || got.LaunchCount != 1 || got.State != actionclass.GrantInFlight {
		t.Fatalf("run-now launch count=%d state=%s", got.LaunchCount, got.State)
	}
}

// 合法本机操作不携带跨节点许可，必须继续走原目标端入口。
func TestLCCrossNodeForwardKeepsLocalTaskStartUsable(t *testing.T) {
	f := newLifecycleCrossNodeFixture(t)
	// The local gateway checks the real active chat, not just the token's
	// claimed session key. Attach the fixture's root to the account registry.
	registryPath := filepath.Join(t.TempDir(), "registry.json")
	raw, err := json.Marshal(map[string]any{"dirs": []fs.RootInfo{f.rootA}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(registryPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	registry := fs.NewRegistry(registryPath)
	if err := registry.Load(); err != nil {
		t.Fatal(err)
	}
	f.handler.AppContext.Dirs = registry
	manager, err := f.handler.AppContext.GetSessionManager(f.rootA.ID)
	if err != nil {
		t.Fatal(err)
	}
	chat, err := manager.Create(f.ctx, session.CreateInput{Type: session.TypeChat, Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	f.callerToken = f.handler.CallerRegistry.Issue(agentgw.CallerIdentity{UserID: "acct-1", NodeName: "home", RootID: f.rootA.ID, SessionKey: chat.Key, Role: agentgw.RoleChat})
	target := "/local/api/agent/tasks/" + f.taskA + "/start?root=" + f.rootA.ID + "&reason=local"
	req := httptest.NewRequest(http.MethodPost, target,
		strings.NewReader(`{"root_id":"`+f.rootA.ID+`","reason":"local"}`))
	req.RemoteAddr = "127.0.0.1:50000"
	req.Host = "127.0.0.1:7331"
	req.Header.Set("X-MindFS-Local", "1")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-MindFS-Caller-Token", f.callerToken)
	rec := httptest.NewRecorder()
	f.handler.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("local task start status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
}

func TestLCCrossNodeRetiredTaskGrantExplainsProjectRecovery(t *testing.T) {
	f := newLifecycleFixture(t, false)
	response := f.start("act-retired-task")
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "project_grant_unsupported") || !strings.Contains(response.Body.String(), "project conversation") {
		t.Fatalf("unsupported start status=%d body=%s", response.Code, response.Body.String())
	}
	rec, ok := f.findRecord("act-retired-task")
	if !ok || rec.LaunchAttempted || rec.LaunchCount != 0 {
		t.Fatalf("unsupported grant consumed: %+v", rec)
	}
}
