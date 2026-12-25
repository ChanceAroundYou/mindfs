package main

import (
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync/atomic"

	"mindfs/internal/sessionipc"
	"mindfs/server/app"
)

// A channel address only discovers the daemon. OS login checks on the
// client are an optimization. The server independently checks every peer.
func channelClient(g agentCLIGlobals, override, token string, tty bool) (*agentCLIClient, error) {
	addr, managed := os.LookupEnv(sessionipc.Env)
	if managed {
		if g.addr != "" || g.operator != "" || g.callerToken != "" || token != "" {
			return nil, &agentUsageError{err: errors.New("managed session uses its own channel; omit --addr, --caller-token and --operator-stdin")}
		}
	} else {
		if g.addr != "" || g.operator != "" || g.callerToken != "" || token != "" || override != "" || os.Getenv("MINDFS_ADDR") != "" || os.Getenv("MINDFS_CALLER_TOKEN") != "" || !sessionipc.HasLogin() {
			return nil, nil
		}
		ep, err := app.ReadLocalCLIEndpoint("")
		if err != nil || ep.Channel == "" {
			return nil, nil
		}
		addr = ep.Channel
	}
	client, err := sessionipc.Client(addr)
	if err != nil {
		return nil, err
	}
	client.Transport = &receiptTransport{next: client.Transport, id: g.requestID}
	return &agentCLIClient{baseURL: "http://localhost", node: strings.TrimSpace(g.node), root: strings.TrimSpace(g.root), user: strings.TrimSpace(g.user),
		wantsJSON: g.jsonVal || (!g.jsonSet && !tty), confirm: g.confirm, reason: strings.TrimSpace(g.reason), http: client}, nil
}

// A CLI command can include multiple writes. Number the subrequests so a
// supplied request identifier cannot be accidentally reused within one call.
type receiptTransport struct {
	next http.RoundTripper
	id   string
	seq  atomic.Uint64
}

func (t *receiptTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	req := r.Clone(r.Context())
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		resp, err := t.next.RoundTrip(req)
		if err != nil && r.Context().Err() == nil && r.Body == nil {
			return t.next.RoundTrip(r.Clone(r.Context()))
		}
		return resp, err
	}
	id := t.id
	if id == "" {
		id = rand.Text()
	} else if n := t.seq.Add(1); n > 1 {
		id = fmt.Sprintf("%s.%d", id, n)
	}
	req.Header.Set("X-MindFS-Request-ID", id)
	resp, err := t.next.RoundTrip(req)
	if err != nil {
		return nil, fmt.Errorf("write outcome unknown, check before repeating, --request-id %s: %w", id, err)
	}
	if resp.Header == nil {
		resp.Header = make(http.Header)
	}
	resp.Header.Set("X-MindFS-Request-ID", id)
	if resp.StatusCode >= 500 {
		resp.Body.Close()
		return nil, fmt.Errorf("write HTTP %d, check outcome before repeating, --request-id %s", resp.StatusCode, id)
	}
	return resp, nil
}

func responseReadError(resp *http.Response, err error) error {
	if id := resp.Header.Get("X-MindFS-Request-ID"); id != "" {
		return fmt.Errorf("check original operation before repeating, --request-id %s: %w", id, err)
	}
	return err
}
