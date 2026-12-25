package main

import (
	"bytes"
	"errors"
	"fmt"
	"mindfs/internal/sessionipc"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
)

func TestSessionChannelWhoami(t *testing.T) {
	legacy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected HTTP fallback"); w.WriteHeader(403) }))
	defer legacy.Close()
	listener, err := sessionipc.Listen()
	if errors.Is(err, syscall.ENOPROTOOPT) || errors.Is(err, syscall.ENOSYS) {
		t.Skip("kernel lacks SO_PEERPIDFD")
	}
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/local/api/agent/whoami" || r.Header.Get(callerTokenHeaderName) != "" || r.Header.Get("Authorization") != "" {
			t.Errorf("wrong path or credential sent to channel")
		}
		fmt.Fprint(w, `{"role":"chat","session_key":"original"}`)
	})}
	go server.Serve(listener)
	defer server.Close()
	t.Setenv(sessionipc.Env, listener.Addr().String())
	t.Setenv("MINDFS_CALLER_TOKEN", "old-test-value")
	t.Setenv("MINDFS_ADDR", legacy.URL)
	run := func(want bool, args ...string) {
		t.Helper()
		var out, stderr bytes.Buffer
		code, err := agentCLIDispatch(append([]string{"whoami", "--json"}, args...), &out, &stderr, "", "", "", false)
		if err != nil || (code == 0) != want || want && !strings.Contains(out.String(), "original") {
			t.Fatalf("code=%d err=%v output=%s stderr=%s", code, err, out.String(), stderr.String())
		}
	}
	run(true)
	run(false, "--caller-token", "unrelated")
	run(false, "--operator-stdin", "user")
	run(false, "--addr", legacy.URL)
	server.Close()
	run(false)
}
