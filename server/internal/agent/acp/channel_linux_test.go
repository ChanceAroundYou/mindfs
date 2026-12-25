package acp

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDedicatedACPChannel(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	runtime := NewRuntime(ctx)
	defer runtime.CloseAll()
	cmd := filepath.Join(t.TempDir(), "dsh")
	if err := os.WriteFile(cmd, []byte(`#!/bin/sh
while read -r line; do
 id=$(printf '%s' "$line" | sed -n 's/.*"id": *\([0-9]*\).*/\1/p')
 case "$line" in
 *initialize*) result='{"protocolVersion":1,"agentCapabilities":{}}';;
 *session/new*) result='{"sessionId":"acp"}';;
 *) result='{}';;
 esac
 printf '{"jsonrpc":"2.0","id":%s,"result":%s}\n' "$id" "$result"
done
`), 0700); err != nil {
		t.Fatal(err)
	}
	open := func(key string) *session {
		s, err := runtime.OpenSession(ctx, OpenOptions{SessionKey: key, AgentName: "dsh", Command: cmd, RootPath: filepath.Dir(cmd), Dedicated: true})
		if err != nil {
			t.Fatal(err)
		}
		return s.(*session)
	}
	a, b := open("a"), open("b")
	defer b.Close()
	if a.ProcessID() <= 0 || a.ProcessID() == b.ProcessID() || len(runtime.ProcessIDs()) != 0 {
		t.Fatal("ACP shared the managed process")
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if b.ProcessID() <= 0 {
		t.Fatal("lost sibling")
	}
}
