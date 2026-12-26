package app

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mindfs/internal/sessionipc"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/api"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/session"
)

// Run with MINDFS_INTEGRATION_CLI pointing to a freshly built CLI. Only the
// test listener and temporary roots are used. A busy receiver avoids model calls.
func TestSessionLinkWorkerCLI(t *testing.T) {
	runSessionLinkCLI(t, false)
}

func TestSessionLinkRegisteredSenderCLI(t *testing.T) {
	runSessionLinkCLI(t, true)
}

func runSessionLinkCLI(t *testing.T, registered bool) {
	t.Helper()
	cli := os.Getenv("MINDFS_INTEGRATION_CLI")
	if cli == "" {
		t.Skip("set MINDFS_INTEGRATION_CLI to run the session channel integration test")
	}
	m, parent := newWorkerAccountFixture(t)
	m.SetNodeIdentity("node-id", "worker1")
	listener, err := sessionipc.Listen()
	if err != nil {
		t.Fatal(err)
	}
	registry := agentgw.NewCallerRegistry()
	ch := agentgw.NewSessionChannels(listener.Addr().String())
	registry.Channels = ch
	m.shared.callerRegistry = registry
	ch.Receipts, err = agentgw.OpenReceipts(filepath.Join(parent, "receipts.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ch.Receipts.Close()
	m.shared.projectMap, err = controlsync.NewProjectMapAt(parent)
	if err != nil {
		t.Fatal(err)
	}
	m.shared.projectOwnerIndex, err = controlsync.NewProjectOwnerIndexAt(parent)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := m.Workspace("other-user")
	if err != nil {
		t.Fatal(err)
	}
	chat := func(root string) string {
		dir := filepath.Join(parent, root)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if _, err := ws.Dirs.Upsert(dir); err != nil {
			t.Fatal(err)
		}
		mgr, err := ws.GetSessionManager(root)
		if err != nil {
			t.Fatal(err)
		}
		s, err := mgr.Create(t.Context(), session.CreateInput{Type: session.TypeChat, Agent: "codex"})
		if err != nil {
			t.Fatal(err)
		}
		return s.Key
	}
	a, b := chat("source"), chat("receiver")
	// An unrelated primary profile may use the very same node/root IDs.
	for _, node := range []string{"worker1", "receiver-id"} {
		if _, err := m.shared.projectMap.RegisterRoot(controlsync.RootObservation{NodeID: node, RootID: "receiver", RootInstance: "another-profile-" + node}); err != nil {
			t.Fatal(err)
		}
	}
	hub := ws.GetSessionStreamHub()
	hub.SetPendingUser("receiver", b, "", "codex", "", "", "", "", "", false, "busy")
	target := "worker1"
	var routes http.Handler
	if !registered {
		_, routes = m.httpRoutes("test")
	} else {
		target = "peer"
		root, err := ws.GetRoot("source")
		if err != nil {
			t.Fatal(err)
		}
		_, err = ws.ChatProjects.RegisterRoot(controlsync.RootObservation{NodeID: "sender-host", RootID: "source", RootInstance: pilotRootInstance("sender-host", root)})
		if err != nil {
			t.Fatal(err)
		}
		m.dispatchRemoteEnabled = true
		m.dispatchNodeToken = "fixture"
		sourceMap := ws.ChatProjects
		ws.ChatProjects, err = controlsync.NewProjectMapAt(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		dstRoot, err := ws.GetRoot("receiver")
		if err != nil {
			t.Fatal(err)
		}
		_, err = ws.ChatProjects.RegisterRoot(controlsync.RootObservation{NodeID: "receiver-host", RootID: "receiver", RootInstance: pilotRootInstance("receiver-host", dstRoot)})
		if err != nil {
			t.Fatal(err)
		}
		m.shared.relayInstanceID = "receiver-id"
		m.SetNodeIdentity("receiver-host", "receiver-host")
		dest := m.NewHTTPHandler(ws, "test")
		remote := httptest.NewTLSServer(http.StripPrefix("/relay/peer", dest.Routes()))
		defer remote.Close()
		ws.ChatProjects = sourceMap
		m.shared.relayInstanceID = "node-id"
		m.SetNodeIdentity("sender-host", "worker1")
		sender := m.NewHTTPHandler(ws, "test")
		sender.AgentRouter, err = agentgw.NewRouter(agentgw.RouterConfig{PrimaryURL: remote.URL, HTTPClient: remote.Client(), Nodes: func() []agentgw.Node {
			return []agentgw.Node{{ID: "receiver-id", Name: "peer", Role: "worker"}}
		}})
		if err != nil {
			t.Fatal(err)
		}
		routes = sender.Routes()
	}
	srv := api.NewSessionChannelServer(ch, routes)
	go srv.Serve(listener)
	defer srv.Close()
	send := func(key, rid string, want string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", `read ready && exec "$@"`, "test", cli, "session", "send", b, "test payload", "--root", "receiver", "--node", target, "--request-id", rid, "--json")
		cmd.Env = []string{"HOME=" + parent, "XDG_CONFIG_HOME=" + parent, sessionipc.Env + "=" + ch.Address()}
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		if err = cmd.Start(); err != nil {
			t.Fatal(err)
		}
		end := ch.Bind(agentgw.CallerIdentity{NodeName: "worker1", UserID: ws.RuntimeUserID(), RootID: "source", SessionKey: key, Agent: "codex", Role: agentgw.RoleChat}, func() int { return cmd.Process.Pid })
		defer end()
		fmt.Fprintln(in, "bound")
		in.Close()
		err = cmd.Wait()
		if (err == nil) != (want == "") || !strings.Contains(out.String(), want) {
			t.Fatalf("CLI: %v %s", err, out.String())
		}
	}
	send("nonexistent", "other", "mandate_missing")
	if hub.HasQueuedSessionMessage(b) {
		t.Fatal("missing caller queued a message")
	}
	send(a, "first", "")
	send(a, "first", "request_already_recorded")
	if registered {
		if _, err := ws.ChatProjects.Unbind("sender-host", "source"); err != nil {
			t.Fatal(err)
		}
		send(a, "after-unbind", "mandate_missing")
	}
	q, ok := hub.FreezeQueuedSessionMessages(b)
	if !ok || len(q) != 1 || q[0].Content != "test payload" || q[0].Sender == nil ||
		q[0].Sender.FromSessionKey != a || q[0].Sender.FromRootID != "source" || q[0].Sender.FromRole != "chat" || q[0].Sender.HopDepth != 1 {
		t.Fatalf("wrong queued delivery: %+v", q)
	}
}
