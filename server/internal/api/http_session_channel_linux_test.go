package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"mindfs/internal/sessionipc"
	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/api/usecase"
)

func TestManagedSessionPeer(t *testing.T) {
	if addr := os.Getenv("MINDFS_TEST_CHANNEL"); addr != "" {
		if os.Getenv("MINDFS_TEST_DENIED") == "" {
			var start string
			if _, err := fmt.Scanln(&start); err != nil || start != "bound" {
				t.Fatal("missing channel binding")
			}
		}
		client, err := sessionipc.Client(addr)
		if err != nil {
			t.Fatal(err)
		}
		check := func(path string, code int, header string) {
			t.Helper()
			req, err := http.NewRequest("GET", "http://localhost"+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			if header != "" {
				req.Header.Set(header, "invalid")
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != code {
				t.Fatalf("response %d want %d", resp.StatusCode, code)
			}
			if code == 200 && path == "/local/api/agent/tasks" {
				payload, err := io.ReadAll(resp.Body)
				if err != nil || !strings.Contains(string(payload), os.Getenv("MINDFS_TEST_TASK")) {
					t.Fatal("task outside expected fixture")
				}
				return
			}
			if code == 200 {
				var id agentgw.CallerIdentity
				if err := json.NewDecoder(resp.Body).Decode(&id); err != nil || id.UserID != "u" || id.SessionKey != "original" || id.Role != agentgw.RoleChat {
					t.Fatal("wrong identity")
				}
			}
		}
		const path = "/local/api/agent/whoami"
		if os.Getenv("MINDFS_TEST_DENIED") != "" {
			check(path, 403, "")
			return
		}
		check(path, 200, "")
		check("/local/api/agent/tasks", 200, "")
		if cli := os.Getenv("MINDFS_INTEGRATION_CLI"); cli != "" {
			for _, args := range [][]string{{"task", "list", "--json"}, {"task", "get", os.Getenv("MINDFS_TEST_TASK"), "--json"}} {
				cmd := exec.Command(cli, args...)
				cmd.Env = append(os.Environ(), sessionipc.Env+"="+addr)
				out, err := cmd.CombinedOutput()
				if err != nil || !strings.Contains(string(out), os.Getenv("MINDFS_TEST_TASK")) {
					fmt.Fprintf(os.Stderr, "%s: %v %s", args[1], err, out)
					t.Fatal("CLI task lookup failed")
				}
			}
		}

		check(path+"?user=other", 403, "")
		check(path, 403, "Authorization")
		check(path, 403, "Cookie")
		check(path, 403, callerTokenHeaderName)
		check(path, 403, "X-Forwarded-For")
		check("/local/api/restart", 403, "")
		check("/api/users", 403, "")
		fmt.Println("ready")
		var value string
		fmt.Scanln(&value)
		check(path, 403, "")
		return
	}
	l, err := sessionipc.Listen()
	if errors.Is(err, syscall.ENOPROTOOPT) || errors.Is(err, syscall.ENOSYS) {
		t.Skip("kernel lacks SO_PEERPIDFD")
	}
	if err != nil {
		t.Fatal(err)
	}
	ch := agentgw.NewSessionChannels(l.Addr().String())
	f := newGovernanceFixture(t)
	h := f.handler
	h.AppContext.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: h.NodeName}, "u")
	h.LocalAgentAuthority = actionclass.NewAuthorizer(nil, nil)
	srv := NewSessionChannelServer(ch, h.Routes())
	go srv.Serve(l)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	spawn := func() *exec.Cmd {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestManagedSessionPeer$")
		cmd.Env = append(os.Environ(), "MINDFS_TEST_CHANNEL="+l.Addr().String(), "MINDFS_TEST_TASK="+f.taskID)
		return cmd
	}
	cmd := spawn()
	input, _ := cmd.StdinPipe()
	output, _ := cmd.StdoutPipe()
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	end := ch.Bind(agentgw.CallerIdentity{NodeName: "home", UserID: "u", RootID: f.root.ID, Role: agentgw.RoleChat, SessionKey: "original"}, func() int { return cmd.Process.Pid })
	fmt.Fprintln(input, "bound")
	var ready string
	fmt.Fscanln(output, &ready)
	if ready != "ready" {
		rest, _ := io.ReadAll(output)
		t.Fatalf("child failed: %s %s", ready, rest)
	}
	other := spawn()
	other.Env = append(other.Env, "MINDFS_TEST_DENIED=1")
	if out, err := other.CombinedOutput(); err != nil {
		t.Fatalf("sibling: %v %s", err, out)
	}
	end()
	fmt.Fprintln(input, "revoked")
	input.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}
