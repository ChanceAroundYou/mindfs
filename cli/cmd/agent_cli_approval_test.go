package main

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// approval 子命令是薄客户端：list/get/wait/cancel 打 /local/api/agent/approvals*，
// wait 用分片长轮询，退出码按 §4.2（executed=0，拒绝/失败/超时=13）。

func TestCLIApprovalUsageListsSubcommands(t *testing.T) {
	var stdout, stderr strings.Builder
	agentCLIApproval([]string{"--help"}, &agentCLIClient{}, &stdout, &stderr)
	out := stdout.String() + stderr.String()
	for _, sub := range []string{"list", "get", "wait", "cancel"} {
		if !strings.Contains(out, sub) {
			t.Errorf("approval usage missing subcommand %q:\n%s", sub, out)
		}
	}
}

func TestCLIApprovalUnknownOrMissing(t *testing.T) {
	for _, args := range [][]string{{}, {"bogus"}} {
		var stdout, stderr strings.Builder
		code := agentCLIApproval(args, &agentCLIClient{}, &stdout, &stderr)
		if code != exitUsage {
			t.Errorf("args %v: code = %d, want %d", args, code, exitUsage)
		}
	}
}

func TestCLIApprovalListGetCancel(t *testing.T) {
	h := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/approvals"):
			_, _ = w.Write([]byte(`{"approvals":[{"id":"appr_1","status":"pending","summary":"删除会话"}]}`))
		case strings.HasSuffix(r.URL.Path, "/cancel"):
			_, _ = w.Write([]byte(`{"approval":{"id":"appr_1","status":"cancelled"}}`))
		default:
			_, _ = w.Write([]byte(`{"id":"appr_1","status":"pending","summary":"删除会话"}`))
		}
	}
	client := newSessionTestClient(t, h, "")

	var so, se strings.Builder
	if code := agentCLIApproval([]string{"list"}, client, &so, &se); code != exitOK {
		t.Fatalf("list code = %d, want 0 (stderr=%s)", code, se.String())
	}
	if !strings.Contains(so.String(), "appr_1") {
		t.Fatalf("list output missing id: %s", so.String())
	}

	so.Reset()
	if code := agentCLIApproval([]string{"get", "appr_1"}, client, &so, &se); code != exitOK {
		t.Fatalf("get code = %d, want 0 (stderr=%s)", code, se.String())
	}
	if !strings.Contains(so.String(), "appr_1") {
		t.Fatalf("get output missing id: %s", so.String())
	}

	so.Reset()
	if code := agentCLIApproval([]string{"cancel", "appr_1"}, client, &so, &se); code != exitOK {
		t.Fatalf("cancel code = %d, want 0 (stderr=%s)", code, se.String())
	}
}

func TestCLIApprovalWaitTimeoutPrintsLastStatus(t *testing.T) {
	prev := approvalWaitSliceDuration
	approvalWaitSliceDuration = 5 * time.Millisecond
	t.Cleanup(func() { approvalWaitSliceDuration = prev })

	h := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"approval":{"id":"a","status":"pending"},"timed_out":true}`))
	}
	client := newSessionTestClient(t, h, "")
	var so, se strings.Builder
	code := agentCLIApproval([]string{"wait", "a", "--timeout", "20ms"}, client, &so, &se)
	if code != exitDenied {
		t.Fatalf("code = %d, want %d (stderr=%s)", code, exitDenied, se.String())
	}
	// §4.2：超时退出码 13 且 stdout 打最后一行状态，让调用方知道卡在哪。
	if !strings.Contains(so.String(), "pending") {
		t.Fatalf("timeout must print last status to stdout, got %q", so.String())
	}
}

func TestCLIApprovalWait(t *testing.T) {
	prev := approvalWaitSliceDuration
	approvalWaitSliceDuration = 5 * time.Millisecond
	t.Cleanup(func() { approvalWaitSliceDuration = prev })

	cases := []struct {
		name   string
		body   string
		args   []string
		expect int
	}{
		{"executed", `{"approval":{"id":"a","status":"executed"},"timed_out":false}`, []string{"wait", "a"}, exitOK},
		{"rejected", `{"approval":{"id":"a","status":"rejected"},"timed_out":false}`, []string{"wait", "a"}, exitDenied},
		{"failed", `{"approval":{"id":"a","status":"failed","execution_error":"boom"},"timed_out":false}`, []string{"wait", "a"}, exitDenied},
		{"timeout", `{"approval":{"id":"a","status":"pending"},"timed_out":true}`, []string{"wait", "a", "--timeout", "20ms"}, exitDenied},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}
			client := newSessionTestClient(t, h, "")
			var so, se strings.Builder
			if code := agentCLIApproval(tc.args, client, &so, &se); code != tc.expect {
				t.Fatalf("code = %d, want %d (stderr=%s)", code, tc.expect, se.String())
			}
		})
	}
}
