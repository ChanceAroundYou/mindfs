package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/agent"
	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/auth"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/mindfs"
	"mindfs/server/internal/nodeinfo"
	"mindfs/server/internal/session"
)

type reviewProcessConfig struct {
	ControllerURL, AuthPath, ReadyPath string
	Origin                             controlsync.ProjectRef
}
type reviewProcessReady struct {
	URL    string
	DBPath string
	Ref    controlsync.ProjectRef
}

// This test uses two OS processes, real HTTP handlers and the production
// delivery path. A scripted isolated Claude stream receives the steer; the
// fixture sends the worker's correlated reply after inspecting that receipt.
func TestProjectReviewRemoteProcesses(t *testing.T) {
	for _, loseAck := range []bool{false, true} {
		t.Run(map[bool]string{false: "confirmed_submission", true: "lost_delivery_ack"}[loseAck], func(t *testing.T) { testProjectReviewRemoteProcesses(t, loseAck) })
	}
}

func testProjectReviewRemoteProcesses(t *testing.T, loseAck bool) {
	t.Setenv(mindfs.TestTaskDBDirEnv, t.TempDir())
	f := newProjectSessionReviewWriteFixture(t)
	refs := forwardTestRefs{"home": f.turn.Ref}
	var workerURL string
	var lostReplyAck, revoked atomic.Bool
	var wakeCount atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/relay/worker/") {
			if workerURL == "" {
				http.Error(w, "worker unavailable", 503)
				return
			}
			target, _ := url.Parse(workerURL)
			p := httputil.NewSingleHostReverseProxy(target)
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			var command projectPeerCommand
			_ = json.Unmarshal(body, &command)
			if loseAck && command.Review != nil && command.Review.Operation == "deliver" {
				p.ModifyResponse = func(resp *http.Response) error {
					resp.Body.Close()
					resp.StatusCode = http.StatusServiceUnavailable
					resp.Status = "503 Service Unavailable"
					resp.Body = io.NopCloser(strings.NewReader("ack lost"))
					resp.ContentLength = -1
					resp.Header.Del("Content-Length")
					return nil
				}
			}
			r.URL.Path = strings.TrimPrefix(r.URL.Path, "/relay/worker")
			p.ServeHTTP(w, r)
			return
		}
		switch r.URL.Path {
		case "/api/project-command/verify":
			f.h.handleProjectPeerReceipt(w, r)
		case "/api/project-command/forward":
			{
				rec := httptest.NewRecorder()
				f.h.handleProjectViaController(rec, r)
				if rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), `"wake_dispatched":true`) {
					wakeCount.Add(1)
				}
				if rec.Code == http.StatusOK && loseAck && lostReplyAck.CompareAndSwap(false, true) {
					http.Error(w, "reply ack lost", http.StatusServiceUnavailable)
					return
				}
				t.Logf("controller forward status=%d body=%s", rec.Code, rec.Body.String())
				w.WriteHeader(rec.Code)
				_, _ = w.Write(rec.Body.Bytes())
				return
			}

		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	readyPath := filepath.Join(t.TempDir(), "ready.json")
	cfg := reviewProcessConfig{ControllerURL: server.URL, AuthPath: filepath.Join(filepath.Dir(f.root.RootPath), "users.json"), ReadyPath: readyPath, Origin: f.turn.Ref}
	encoded, _ := json.Marshal(cfg)
	child := exec.Command(os.Args[0], "-test.run=^TestProjectReviewRemoteChild$", "-test.v")
	child.Env = append(os.Environ(), "MINDFS_REVIEW_PROCESS="+string(encoded))
	var logs bytes.Buffer
	child.Stdout = &logs
	child.Stderr = &logs
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
	var ready reviewProcessReady
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(readyPath)
		if err == nil && json.Unmarshal(b, &ready) == nil && ready.URL != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if ready.URL == "" {
		t.Fatalf("worker did not start: %s", logs.String())
	}
	workerURL = ready.URL
	refs["worker"] = ready.Ref
	router, err := agentgw.NewRouter(agentgw.RouterConfig{PrimaryURL: server.URL, LocalBaseURL: server.URL, Nodes: func() []agentgw.Node {
		return []agentgw.Node{{ID: "home", Name: "home", Role: "controller"}, {ID: "worker", Name: "worker", Role: "worker"}}
	}})
	if err != nil {
		t.Fatal(err)
	}
	f.h.AgentRouter = router
	f.h.ProjectRefs = refs
	f.h.DispatchRemoteEnabled = true
	f.h.DispatchNodeToken = "fixture-only"
	f.h.LocalAgentAuthority = actionclass.NewAuthorizer(projectPeerRefStub{ref: f.turn.Ref}, &projectPeerTestOwnership{})
	f.h.TargetExecutionRecheck = func(context.Context, actionclass.Request) error { return nil }
	f.h.ProjectSessionReviewRecheck = func(context.Context, actionclass.Request) error {
		if revoked.Load() {
			return errors.New("revoked")
		}
		return nil
	}
	msg, _, err := f.svc.PostProjectDialogMessage(t.Context(), mindfs.ProjectDialogMessageInput{RootID: f.root.ID, Ref: f.turn.Ref, ContextKey: mindfs.ProjectMainContextKey, OwnerID: f.turn.OwnerID, Origin: mindfs.ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main", ClientMessageID: "one-user-message", Body: "request isolated review"})
	if err != nil {
		t.Fatal(err)
	}
	out, err := f.h.WriteProjectSessionReviewForTurn(f.ctx, f.turn, mindfs.ProjectSessionReviewWrite{Node: "worker", Root: ready.Ref.RootID, Session: "worker-session", Input: "inspect fixture"}, msg.ID, func(context.Context) error { return nil })
	if err != nil {
		t.Fatalf("send: %v child=%s", err, logs.String())
	}
	var receipt projectSessionReviewReceipt
	wantDelivery := "submitted"
	if loseAck {
		wantDelivery = "unknown"
	}
	if json.Unmarshal(out, &receipt) != nil || receipt.Delivery != wantDelivery {
		t.Fatalf("send receipt %s", out)
	}
	seen, err := http.Get(workerURL + "/test/seen")
	if err != nil {
		t.Fatal(err)
	}
	seenBody, _ := io.ReadAll(seen.Body)
	seen.Body.Close()
	if seen.StatusCode != 200 || !strings.Contains(string(seenBody), receipt.RequestID) || !strings.Contains(string(seenBody), "inspect fixture") {
		t.Fatalf("worker did not receive steer: %d %s", seen.StatusCode, seenBody)
	}
	retry := func() projectSessionReviewReceipt {
		data, err := f.h.WriteProjectSessionReviewForTurn(f.ctx, f.turn, mindfs.ProjectSessionReviewWrite{Node: "worker", Root: ready.Ref.RootID, Session: "worker-session", Input: "inspect fixture"}, msg.ID, func(context.Context) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		var r projectSessionReviewReceipt
		if json.Unmarshal(data, &r) != nil || r.RequestID != receipt.RequestID {
			t.Fatalf("retry receipt %s", data)
		}
		return r
	}
	if again := retry(); again.PeerDelivery != "submitted" {
		t.Fatalf("peer status %+v", again)
	}
	workerURL = ""
	if offline := retry(); offline.PeerDelivery != "unavailable" || offline.Delivery != wantDelivery {
		t.Fatalf("offline status %+v", offline)
	}
	workerURL = ready.URL
	seen, err = http.Get(workerURL + "/test/seen")
	if err != nil {
		t.Fatal(err)
	}
	seenBody, _ = io.ReadAll(seen.Body)
	seen.Body.Close()
	if strings.Count(string(seenBody), "\n") != 1 {
		t.Fatalf("duplicate steer: %s", seenBody)
	}
	if err := f.svc.RouterServiceForRoot(f.root.ID).FinishProjectContextTurn(t.Context(), f.turn); err != nil {
		t.Fatal(err)
	}
	// After the originating turn is gone a new turn can inspect both records
	// by request ID, without reconstructing the message or sending another steer.
	// Reopen the same isolated ledger using a fresh controller service.
	// This discards the sender's old turn, in-memory hooks and context cache.
	if loseAck {
		f.svc = mindfs.NewService(singleRootProviderT{root: f.root})
		f.h.AppContext.Kanban = f.svc
		t.Cleanup(func() { f.svc.RouterServiceForRoot(f.root.ID).Close() })
	}
	f.svc.SetProjectReviewPeerDelivery(f.h.ReadProjectReviewPeerDelivery)
	main, ok, err := f.svc.ResolveProjectContext(t.Context(), f.root.ID, f.turn.ProjectID, mindfs.ProjectMainContextKey)
	if err != nil || !ok {
		t.Fatalf("missing main: %v", err)
	}
	rs := f.svc.RouterServiceForRoot(f.root.ID)
	next, err := rs.BeginProjectContextTurn(t.Context(), main, "review-followup")
	if err != nil {
		t.Fatal(err)
	}
	followup := mindfs.WithProjectContextTurn(t.Context(), next)
	wantState := wantDelivery
	if loseAck {
		wantState = "delivery_unknown"
	}
	checkStatus := func(want string) {
		t.Helper()
		status, err := f.svc.ProjectSessionReviewStatus(followup, f.root.ID, receipt.RequestID)
		if err != nil || status.PeerDelivery != want || status.TargetNode != ready.Ref.NodeID || status.TargetRoot != ready.Ref.RootID || status.State != wantState {
			t.Fatalf("read-only peer status: got %+v, want %s err=%v", status, want, err)
		}
	}
	checkStatus("submitted")
	workerURL = ""
	checkStatus("unavailable")
	workerURL = ready.URL
	if err = rs.FinishProjectContextTurn(t.Context(), next); err != nil {
		t.Fatal(err)
	}
	checkStatus("unavailable")
	replyBody := `{"request_id":"` + receipt.RequestID + `","reply":"fixture reply"}`
	post := func(body string) (int, string) {
		resp, e := http.Post(workerURL+"/test/reply", "application/json", strings.NewReader(body))
		if e != nil {
			t.Fatal(e)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(data)
	}
	if loseAck {
		simulatePendingReviewDelivery(t, ready.DBPath, receipt.RequestID, func() {
			if code, _ := post(replyBody); code != http.StatusConflict || wakeCount.Load() != 0 {
				t.Fatal("reply accepted without a peer receipt")
			}
		})
	}
	revoked.Store(true)
	if code, _ := post(replyBody); code == http.StatusAccepted || wakeCount.Load() != 0 {
		t.Fatal("reply accepted after revocation")
	}
	revoked.Store(false)
	code, body := post(replyBody)
	if loseAck {
		if code != http.StatusConflict || !lostReplyAck.Load() {
			t.Fatalf("lost reply ack %d %s", code, body)
		}
	} else if code != http.StatusAccepted {
		t.Fatalf("reply %d %s child=%s", code, body, logs.String())
	}
	status, err := f.svc.ProjectSessionReviewStatus(t.Context(), f.root.ID, receipt.RequestID)
	if err != nil || !status.ReplyReceived || status.WakeMessageID == "" || status.LastError != "" {
		t.Fatalf("status=%+v err=%v", status, err)
	}
	code, body = post(replyBody)
	if code != http.StatusAccepted || !strings.Contains(body, `"wake_dispatched":false`) {
		t.Fatalf("duplicate %d %s", code, body)
	}
	code, _ = post(`{"request_id":"` + receipt.RequestID + `","reply":"different reply"}`)
	if code == http.StatusAccepted {
		t.Fatal("accepted conflicting reply")
	}
	if wakeCount.Load() != 1 {
		t.Fatalf("wake count=%d", wakeCount.Load())
	}
	verifyReviewLedgers(t, ready.DBPath, receipt.RequestID, status.WakeMessageID)
}

func TestProjectReviewRemoteChild(t *testing.T) {
	raw := os.Getenv("MINDFS_REVIEW_PROCESS")
	if raw == "" {
		t.Skip("subprocess helper")
	}
	var cfg reviewProcessConfig
	if json.Unmarshal([]byte(raw), &cfg) != nil {
		t.Fatal("bad child config")
	}
	dir := t.TempDir()
	t.Setenv(mindfs.TestTaskDBDirEnv, dir)
	project := filepath.Join(dir, "project")
	if err := os.MkdirAll(project, 0755); err != nil {
		t.Fatal(err)
	}
	registry := fs.NewRegistry(filepath.Join(dir, "registry.json"))
	root, err := registry.Upsert(project)
	if err != nil {
		t.Fatal(err)
	}
	authData, err := os.ReadFile(cfg.AuthPath)
	if err != nil {
		t.Fatal(err)
	}
	authPath := filepath.Join(dir, "users.json")
	if err = os.WriteFile(authPath, authData, 0600); err != nil {
		t.Fatal(err)
	}
	users, err := auth.EnsureStoreAt(authPath)
	if err != nil {
		t.Fatal(err)
	}
	account := users.PrimaryUserID()
	svc := mindfs.NewService(singleRootProviderT{root: root})
	reg := agentgw.NewCallerRegistry()
	ref := controlsync.ProjectRef{ProjectID: cfg.Origin.ProjectID, NodeID: "worker", RootID: root.ID, RootInstance: "worker-instance", Revision: 1}
	refs := forwardTestRefs{"home": cfg.Origin, "worker": ref}
	router, err := agentgw.NewRouter(agentgw.RouterConfig{PrimaryURL: cfg.ControllerURL, LocalBaseURL: cfg.ControllerURL})
	if err != nil {
		t.Fatal(err)
	}
	h := &HTTPHandler{AppContext: &AppContext{Kanban: svc, Auth: users, Dirs: registry}, NodeName: "worker", NodeID: "worker", NodeRole: nodeinfo.RoleWorker, CallerRegistry: reg, AgentRouter: router, ProjectRefs: refs, DispatchRemoteEnabled: true, DispatchNodeToken: "fixture-only", ProjectPeerStatusRecheck: func(context.Context, controlsync.ProjectRef) error { return nil }}
	h.AppContext.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "worker", Registry: reg}, account)
	ctx := context.Background()
	store, err := svc.TaskStoreForRoot(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.CreateTask(ctx, mindfs.Task{ID: "worker-task", RootID: root.ID, Status: mindfs.StatusRunning}, mindfs.TaskEvent{ID: "worker-event", TaskID: "worker-task", Type: "created"}); err != nil {
		t.Fatal(err)
	}
	dbPath := seedMappedWorkerTask(t, svc, ref)
	if err = store.CreateRunflowAndSetEngine(ctx, &mindfs.Runflow{ID: "worker-run", TaskID: "worker-task", Revision: 1, Graph: mindfs.WorkflowDefinition{Nodes: []mindfs.WorkflowNode{{ID: "graph-node", Kind: mindfs.NodeKindAgent}}}}); err != nil {
		t.Fatal(err)
	}
	node, _, err := store.ClaimRunflowNode(ctx, mindfs.RunflowNode{ID: "worker-row", RunID: "worker-run", NodeID: "graph-node", Status: mindfs.RunflowNodePending})
	if err != nil {
		t.Fatal(err)
	}
	if err = store.BeginRunflowNode(ctx, node, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err = store.BindWorkflowNodeSession(ctx, node, "worker-session"); err != nil {
		t.Fatal(err)
	}
	manager, err := h.AppContext.GetSessionManager(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = manager.Create(ctx, session.CreateInput{Key: "worker-session", Type: session.TypeChat, Name: "worker", Agent: "claude-test"}); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(dir, "claude-fixture")
	script := `#!/usr/bin/env python3
import json, sys, os
count = 0
for line in sys.stdin:
    m = json.loads(line)
    if m.get("type") == "control_request":
        print(json.dumps({"type":"control_response", "response":{"subtype":"success", "request_id":m["request_id"], "response":{}}}), flush=True)
    elif m.get("type") == "user":
        count += 1
        with open(os.environ["FIXTURE_PREFIX"] + (".started" if count == 1 else ".seen"), "a") as f: f.write(line)
`
	if err = os.WriteFile(program, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: "claude-test", Protocol: agent.ProtocolClaudeSDK, Command: program, Env: map[string]string{"FIXTURE_PREFIX": program}}}})
	defer pool.CloseAll()
	h.AppContext.Agents = pool
	workerSession, err := pool.GetOrCreate(ctx, agenttypes.OpenSessionInput{SessionKey: wsAgentPoolSessionKey("worker-session", "claude-test"), AgentName: "claude-test", RootPath: project})
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = workerSession.SendMessage(ctx, "initial isolated work") }()
	startDeadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(startDeadline) {
		if _, err = os.Stat(program + ".started"); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatal("isolated stream did not start:", err)
	}
	h.AppContext.GetSessionStreamHub().SetPendingUserAt(root.ID, "worker-session", "worker", "claude-test", "", "", "", "", "", false, "initial isolated work", time.Now())
	caller, active := h.AppContext.WorkerChannel(ctx, agentgw.CallerIdentity{UserID: account, NodeName: "worker", RootID: root.ID, SessionKey: "worker-session", TaskID: "worker-task"}, "worker-row")
	if active == nil || !active() || !caller.WorkerBound {
		t.Fatal("worker channel unavailable")
	}
	token := reg.Issue(caller)
	childServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/project-command":
			h.handleProjectPeerCommand(w, r)
		case "/api/project-command/source-check":
			h.handleProjectSourceCheck(w, r)
		case "/test/seen":
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				if b, err := os.ReadFile(program + ".seen"); err == nil {
					_, _ = w.Write(b)
					return
				}
				time.Sleep(20 * time.Millisecond)
			}
			http.Error(w, "steer not observed", http.StatusNotFound)
		case "/test/reply":
			req := httptest.NewRequest("POST", "/local/api/agent/project-session-review/reply", r.Body)
			req.RemoteAddr = "127.0.0.1:50000"
			req.Host = "127.0.0.1:7433"
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(localHeaderName, localHeaderValue)
			req.Header.Set(callerTokenHeaderName, token)
			h.handleProjectSessionReviewReply(w, req)
		default:
			http.NotFound(w, r)
		}
	}))
	defer childServer.Close()
	b, _ := json.Marshal(reviewProcessReady{URL: childServer.URL, Ref: ref, DBPath: dbPath})
	if err = os.WriteFile(cfg.ReadyPath, b, 0600); err != nil {
		t.Fatal(err)
	}
	select {}
}
