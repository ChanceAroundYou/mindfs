package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mindfs/server/internal/controlsync"
)

func TestIssueLocalBootstrapRelay(t *testing.T) {
	dir := t.TempDir()
	token := "0123456789abcdef0123456789abcdef"
	if err := os.WriteFile(filepath.Join(dir, "control_sync.token"), []byte(token), 0600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		if r.URL.Path != "/mindfs/api/enrollment/tokens" || controlsync.VerifySyncRequest(r, body, controlsync.SyncVerifyOptions{Token: token}) != nil {
			t.Error("wrong path or invalid authentication")
			w.WriteHeader(401)
			return
		}
		var payload map[string]any
		if json.Unmarshal(body, &payload) != nil || payload["name"] != "hasee-wsl" || payload["instance_id"] != "unique-id" {
			t.Errorf("payload %s", body)
		}
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{"token":"relay-secret"}`)
	}))
	defer srv.Close()
	got, err := IssueLocalBootstrapRelay(context.Background(), srv.Client(), srv.URL+"/mindfs", dir, "unique-id", "hasee-wsl", 720)
	if err != nil || got != "relay-secret" || calls != 1 {
		t.Fatalf("got=%q calls=%d err=%v", got, calls, err)
	}
	_, err = IssueLocalBootstrapRelay(context.Background(), srv.Client(), "http://example.com:7331/mindfs", dir, "unique-id", "hasee-wsl", 720)
	if err == nil || calls != 1 {
		t.Fatal("non-loopback endpoint accepted")
	}
	_, err = IssueLocalBootstrapRelay(context.Background(), srv.Client(), srv.URL+"/mindfs", dir, "unique-id", "bad/name", 720)
	if err == nil || strings.Contains(err.Error(), token) || calls != 1 {
		t.Fatalf("invalid name error=%v calls=%d", err, calls)
	}
}
