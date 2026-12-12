package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestCLIDispatchGlobalReasonReachesTaskEscalate 钉住顶层分发下的全局 --reason：
// extractAgentCLIGlobals 会把子命令之后的 --reason 也当全局剥离，escalate 子命令
// 必须回退读 client.reason，否则必带 reason 的 escalate 会退 2 usage。
func TestCLIDispatchGlobalReasonReachesTaskEscalate(t *testing.T) {
	var hits []kanbanHit
	srv := httptest.NewServer(recordKanbanHits(&hits, http.StatusAccepted,
		`{"action_status":"escalated","event_id":"revt_1","task_id":"task_1","requested_action":"task.cancel","yield_required":true}`))
	defer srv.Close()
	var stdout, stderr strings.Builder
	_, err := runAgentCLICommandWithStreams(
		[]string{"task", "escalate", "task_1", "--action", "task.cancel", "--reason", "probe", "--root", "mindfs"},
		&stdout, &stderr, srv.URL, "ltok", "", false)
	if code := ExitCodeOf(err); code != exitEscalated {
		t.Fatalf("exit=%d want %d (stderr=%s)", code, exitEscalated, stderr.String())
	}
	if len(hits) != 1 {
		t.Fatalf("hits=%d want 1", len(hits))
	}
	if got := hits[0].body["reason"]; got != "probe" {
		t.Fatalf("escalate body reason=%v want probe (body=%v)", got, hits[0].body)
	}
	if got := hits[0].body["action"]; got != "task.cancel" {
		t.Fatalf("escalate body action=%v want task.cancel", got)
	}
}
