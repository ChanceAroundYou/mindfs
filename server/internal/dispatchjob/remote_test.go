package dispatchjob

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"mindfs/internal/dispatch"
)

type fakeDoer struct {
	post    func() (int, []byte, error)
	get     func(path string) (int, []byte, error)
	cancel  func(path string)
	headers map[string]string
}

func (d *fakeDoer) DoNodeHeaders(_ context.Context, _, _, method, path string, _ []byte, headers map[string]string) (int, []byte, error) {
	if method == http.MethodPost && strings.HasSuffix(path, "/cancel") {
		if d.cancel != nil {
			d.cancel(path)
		}
		return http.StatusOK, []byte(`{"status":"completed","canceled":true}`), nil
	}
	if method == http.MethodPost {
		d.headers = headers
		return d.post()
	}
	return d.get(path)
}

func remoteReq() RemoteRequest {
	return RemoteRequest{
		Node:   "wsl",
		User:   "acct",
		Origin: "home",
		Body:   Request{Harness: "claude", Model: "claude-sonnet-5", Prompt: "pong"},
	}
}

func TestRunRemoteSuccessMergesMetadata(t *testing.T) {
	doer := &fakeDoer{
		post: func() (int, []byte, error) {
			return http.StatusAccepted, []byte(`{"job_id":"j1","status":"running","exit_code":0}`), nil
		},
		get: func(string) (int, []byte, error) {
			return http.StatusOK, []byte(`{"job_id":"j1","status":"completed","exit_code":0,"receipt":{"status":"ok","exit_code":0,"reply_text":"pong"}}`), nil
		},
	}
	got := RunRemote(context.Background(), doer, RemoteOptions{}, remoteReq())
	if intOf(got["exit_code"]) != dispatch.ExitOK {
		t.Fatalf("exit = %v (%v)", got["exit_code"], got["error"])
	}
	if got["executed_on"] != "wsl" || got["origin_node"] != "home" || got["transport"] != "node" {
		t.Fatalf("metadata missing: %+v", got)
	}
	if got["job_id"] != "j1" {
		t.Fatalf("job_id = %v", got["job_id"])
	}
	if got["reply_text"] != "pong" {
		t.Fatalf("target receipt not preserved: %+v", got)
	}
}

func TestRunRemoteTargetFailureVerdictIsVerbatim(t *testing.T) {
	doer := &fakeDoer{
		post: func() (int, []byte, error) {
			return http.StatusAccepted, []byte(`{"job_id":"j2","status":"running"}`), nil
		},
		get: func(string) (int, []byte, error) {
			return http.StatusOK, []byte(`{"job_id":"j2","status":"completed","exit_code":5,"receipt":{"status":"preflight_failed","exit_code":5,"error":"no credentials"}}`), nil
		},
	}
	got := RunRemote(context.Background(), doer, RemoteOptions{}, remoteReq())
	if intOf(got["exit_code"]) != dispatch.ExitPreflightFailed {
		t.Fatalf("exit = %v, want 5", got["exit_code"])
	}
	if got["status"] != "preflight_failed" {
		t.Fatalf("status = %v", got["status"])
	}
}

func TestRunRemoteUnreachableIsExitSeven(t *testing.T) {
	doer := &fakeDoer{post: func() (int, []byte, error) {
		return 0, nil, errors.New("dial tcp: connection refused")
	}}
	got := RunRemote(context.Background(), doer, RemoteOptions{}, remoteReq())
	if intOf(got["exit_code"]) != dispatch.ExitNodeUnreachable {
		t.Fatalf("exit = %v, want 7", got["exit_code"])
	}
	if got["status"] != "node_unreachable" {
		t.Fatalf("status = %v", got["status"])
	}
}

func TestRunRemoteMissingEndpointIsExitEight(t *testing.T) {
	doer := &fakeDoer{post: func() (int, []byte, error) {
		return http.StatusNotFound, []byte(`{"error":"not found"}`), nil
	}}
	got := RunRemote(context.Background(), doer, RemoteOptions{}, remoteReq())
	if intOf(got["exit_code"]) != dispatch.ExitNodeIncompatible {
		t.Fatalf("exit = %v, want 8", got["exit_code"])
	}
}

func TestRunRemoteTokenRejectionIsExitEight(t *testing.T) {
	doer := &fakeDoer{post: func() (int, []byte, error) {
		return http.StatusUnauthorized, []byte(`{"error":"invalid node token"}`), nil
	}}
	got := RunRemote(context.Background(), doer, RemoteOptions{}, remoteReq())
	if intOf(got["exit_code"]) != dispatch.ExitNodeIncompatible {
		t.Fatalf("exit = %v, want 8", got["exit_code"])
	}
	if got["status"] != "node_incompatible" {
		t.Fatalf("status = %v", got["status"])
	}
}

func TestRunRemoteSendsNodeTokenHeader(t *testing.T) {
	doer := &fakeDoer{
		post: func() (int, []byte, error) {
			return http.StatusAccepted, []byte(`{"job_id":"j3","status":"running"}`), nil
		},
		get: func(string) (int, []byte, error) {
			return http.StatusOK, []byte(`{"job_id":"j3","status":"completed","exit_code":0,"receipt":{"status":"ok","exit_code":0}}`), nil
		},
	}
	RunRemote(context.Background(), doer, RemoteOptions{NodeToken: "secret-token"}, remoteReq())
	if doer.headers[nodeTokenHeader] != "secret-token" {
		t.Fatalf("node token header missing: %+v", doer.headers)
	}
}

func TestRunRemotePollTimeout(t *testing.T) {
	clock := time.Unix(1_700_000_000, 0)
	restore := nowFunc
	nowFunc = func() time.Time { return clock }
	defer func() { nowFunc = restore }()

	doer := &fakeDoer{
		post: func() (int, []byte, error) {
			return http.StatusAccepted, []byte(`{"job_id":"j4","status":"running"}`), nil
		},
		get: func(string) (int, []byte, error) {
			clock = clock.Add(time.Minute)
			return http.StatusOK, []byte(`{"job_id":"j4","status":"running"}`), nil
		},
	}
	got := RunRemote(context.Background(), doer, RemoteOptions{}, remoteReq())
	if intOf(got["exit_code"]) != dispatch.ExitNodeUnreachable {
		t.Fatalf("exit = %v, want 7", got["exit_code"])
	}
	if got["status"] != "poll_timeout" {
		t.Fatalf("status = %v", got["status"])
	}
	if got["job_id"] != "j4" {
		t.Fatalf("job_id = %v", got["job_id"])
	}
}

func TestRunLocalReturnsTargetVerdict(t *testing.T) {
	svc := NewService(Options{Registry: map[string]dispatch.Adapter{"fake": &fakeAdapter{name: "fake", model: "fake-model"}}})
	got := RunLocal(context.Background(), svc, RemoteRequest{
		Node:   "home",
		Origin: "主控",
		Body:   Request{Harness: "fake", Model: "fake-model", Prompt: "pong"},
	})
	if intOf(got["exit_code"]) != dispatch.ExitOK {
		t.Fatalf("exit = %v (%v)", got["exit_code"], got["error"])
	}
	if got["executed_on"] != "home" || got["origin_node"] != "主控" || got["transport"] != "node" {
		t.Fatalf("metadata missing: %+v", got)
	}
}

func TestRunLocalUnknownHarnessIsExitThree(t *testing.T) {
	svc := NewService(Options{Registry: map[string]dispatch.Adapter{"fake": &fakeAdapter{name: "fake", model: "fake-model"}}})
	got := RunLocal(context.Background(), svc, RemoteRequest{
		Node: "home",
		Body: Request{Harness: "nope", Model: "m", Prompt: "p"},
	})
	if intOf(got["exit_code"]) != dispatch.ExitUnknownHarness {
		t.Fatalf("exit = %v, want 3", got["exit_code"])
	}
}

func intOf(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case float64:
		return int(n)
	}
	return 0
}
