package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mindfs/server/internal/agent/types"
)

func TestRouterProviderProjectRetry(t *testing.T) {
	cases := []struct {
		name                string
		statuses            []int
		metrics, structured bool
		want                int
		status              int
	}{
		{"recover", []int{502, 503, 200}, true, false, 3, 200},
		{"last status", []int{502, 503, 504}, true, false, 3, 504},
		{"ordinary", []int{503}, false, false, 1, 503},
		{"review", []int{503}, true, true, 1, 503},
		{"other status", []int{429}, true, false, 1, 429},
		{"truncated", []int{200}, true, false, 1, 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var bodies []string
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				mu.Lock()
				bodies = append(bodies, string(b))
				n := len(bodies)
				mu.Unlock()
				status := tc.statuses[min(n-1, len(tc.statuses)-1)]
				w.WriteHeader(status)
				if status == 200 && tc.name == "truncated" {
					fmt.Fprint(w, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"r\"}}\n\n")
				}
				if status == 200 && tc.name == "recover" {
					fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"output\":[]}}\n\n")
				}
			}))
			defer upstream.Close()
			ctx := t.Context()
			var metrics *types.ProjectMetrics
			if tc.metrics {
				ctx, metrics = types.WithProjectMetrics(ctx, time.Now())
			}
			if tc.structured {
				ctx = types.WithRouterOutputSchema(ctx, json.RawMessage(`{"type":"object"}`))
			}
			ctx, cancel := context.WithCancelCause(ctx)
			defer cancel(nil)
			s := &routerSession{endpoint: upstream.URL, model: "test"}
			address, stop, err := s.startProvider(ctx, cancel)
			if err != nil {
				t.Fatal(err)
			}
			defer stop()
			resp, err := http.Post(address+"/responses", "application/json", strings.NewReader(`{"model":"test","stream":true,"input":[]}`))
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.ReadAll(resp.Body)
			resp.Body.Close()
			mu.Lock()
			defer mu.Unlock()
			if len(bodies) != tc.want || resp.StatusCode != tc.status {
				t.Fatalf("attempts=%d status=%d, want %d %d", len(bodies), resp.StatusCode, tc.want, tc.status)
			}
			for _, b := range bodies {
				if b != bodies[0] {
					t.Fatal("request body changed between attempts")
				}
			}
			if metrics != nil && metrics.Requests() != int64(tc.want) {
				t.Fatalf("count=%d", metrics.Requests())
			}
		})
	}
}

func TestRouterProviderRetryCancellation(t *testing.T) {
	ctx, metrics := types.WithProjectMetrics(t.Context(), time.Now())
	ctx, cancel := context.WithCancelCause(ctx)
	called := make(chan struct{}, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503); called <- struct{}{} }))
	defer upstream.Close()
	s := &routerSession{endpoint: upstream.URL, model: "test"}
	address, stop, err := s.startProvider(ctx, cancel)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		resp, err := http.Post(address+"/responses", "application/json", strings.NewReader(`{"model":"test","stream":true,"input":[]}`))
		if err == nil {
			resp.Body.Close()
		}
	}()
	<-called
	cancel(context.Canceled)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("cancellation did not stop retry")
	}
	if metrics.Requests() != 1 {
		t.Fatalf("requests=%d", metrics.Requests())
	}
}

func TestRouterProviderSDKRetriesDisabled(t *testing.T) {
	dir := t.TempDir()
	if err := writeRouterProfile(dir, "http://127.0.0.1:1"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, setting := range []string{"request_max_retries=0", "stream_max_retries=0"} {
		if !strings.Contains(string(b), setting) {
			t.Fatalf("missing %s", setting)
		}
	}
}

func TestRouterProviderCLIExhaustion(t *testing.T) {
	cli, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("requires Codex CLI")
	}
	var requests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); w.WriteHeader(503) }))
	defer upstream.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	ctx, metrics := types.WithProjectMetrics(ctx, time.Now())
	s := routerSession{model: "gpt-6.3-astra", command: cli, endpoint: upstream.URL, key: "fixture", instructions: "test", tools: routerWireTestSpecs(), update: func(types.Event) {}}
	err = s.SendMessage(ctx, "test")
	if !errors.Is(err, types.ErrProjectProviderUnavailable) || !strings.Contains(fmt.Sprint(err), "router provider returned HTTP 503") || requests.Load() != 3 || metrics.Requests() != 3 {
		t.Fatalf("error=%v requests=%d metrics=%d", err, requests.Load(), metrics.Requests())
	}
}

func TestRouterProviderConnectionFailureDoesNotRetry(t *testing.T) {
	var count atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
	}))
	defer upstream.Close()
	ctx, metrics := types.WithProjectMetrics(t.Context(), time.Now())
	s := routerSession{endpoint: upstream.URL, model: "test"}
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/responses", strings.NewReader(`{"model":"test","stream":true,"input":[]}`)).WithContext(ctx)
	if err := s.forwardResponses(w, req); err == nil || count.Load() != 1 || metrics.Requests() != 1 {
		t.Fatalf("error=%v requests=%d metrics=%d", err, count.Load(), metrics.Requests())
	}
}
