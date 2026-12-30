package codex

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"mindfs/server/internal/agent/types"
)

// Even with environments disabled some Codex builds inject additional_tools
// (including code mode). Limit both the advertised schema and incoming events.
func (s *routerSession) startProvider(ctx context.Context, abort context.CancelCauseFunc) (string, func(), error) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	route := "/" + rand.Text()
	structured := types.RouterOutputSchemaFromContext(ctx) != nil
	var sequence atomic.Int64
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second, BaseContext: func(net.Listener) context.Context { return ctx }}
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != route+"/responses" {
			http.NotFound(w, r)
			return
		}
		var request int64
		if structured {
			request = sequence.Add(1)
		}
		if err := s.forwardResponses(w, r); err != nil {
			// An app-server may wait for a retry after a rejected stream.
			// A structured review must fail on the original protocol error.
			if structured {
				if ctx.Err() != nil {
					return
				}
				phase, kind := "request", "provider"
				var stream *reviewStreamError
				if errors.As(err, &stream) {
					phase, kind = stream.phase, stream.kind
				}
				if stats := types.ReviewOutputFromContext(ctx); stats != nil {
					stats.RecordFailure(request, phase, kind)
				}
				abort(err)
				return
			}
			s.mu.Lock()
			if s.providerErr == nil {
				s.providerErr = err
			}
			s.mu.Unlock()
		}
	})
	if s.archive != nil && s.compact.ProjectCompactEnabled("codex") {
		s.compactToken = rand.Text()
		s.compact.RegisterProjectTurn(s.compactToken, s.endpoint, s.sessionKey, "codex", s.archive)
	}
	go func() { _ = server.Serve(ln) }()
	return "http://" + ln.Addr().String() + route, func() {
		_ = server.Close()
		if s.compactToken != "" {
			s.compact.UnregisterSession(s.compactToken)
		}
	}, nil
}

func (s *routerSession) forwardResponses(w http.ResponseWriter, r *http.Request) (forwardErr error) {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<20))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return errors.New("invalid router request body")
	}
	body, err := routerModelRequest(r.Context(), b, s.model, s.tools)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return err
	}
	var usage io.Writer
	if s.compactToken != "" {
		var finish func(error)
		body, usage, finish = s.compact.FoldRouterResponses(s.compactToken, s.archive, body)
		defer func() { finish(forwardErr) }()
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	retry := types.HasProjectMetrics(r.Context()) && types.RouterOutputSchemaFromContext(r.Context()) == nil
	var resp *http.Response
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, s.endpoint, bytes.NewReader(body))
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return errors.New("invalid router provider URL")
		}
		req.Header.Set("Authorization", "Bearer "+s.key)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
		types.CountProjectRequest(r.Context())
		resp, err = client.Do(req)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return errors.New("router provider connection failed")
		}
		transient := resp.StatusCode == 502 || resp.StatusCode == 503 || resp.StatusCode == 504
		if !retry || !transient || attempt == 2 {
			if resp.StatusCode != http.StatusOK {
				err := fmt.Errorf("router provider returned HTTP %d", resp.StatusCode)
				if retry && transient && attempt == 2 {
					err = projectProviderUnavailable{err}
					// Record before exposing the response: the SDK can finish immediately.
					s.mu.Lock()
					if s.providerErr == nil {
						s.providerErr = err
					}
					s.mu.Unlock()
				}
				resp.Body.Close()
				w.WriteHeader(resp.StatusCode)
				return err
			}
			break
		}
		resp.Body.Close()
		timer := time.NewTimer(time.Duration(100<<attempt) * time.Millisecond)
		select {
		case <-r.Context().Done():
			timer.Stop()
			return r.Context().Err()
		case <-timer.C:
		}
	}
	defer resp.Body.Close()
	w.Header().Set("Content-Type", "text/event-stream")
	var events io.Reader = resp.Body
	if usage != nil {
		events = io.TeeReader(events, usage)
	}
	if err := copyRouterEvents(r.Context(), w, events, s.tools); err != nil {
		if stats := types.ReviewOutputFromContext(r.Context()); stats != nil {
			stats.StreamErrors.Add(1)
			if errors.Is(err, io.ErrUnexpectedEOF) {
				stats.Truncated.Add(1)
			}
		}
		// Never let a truncated or rejected stream look like a successful turn.
		fmt.Fprint(w, "data: {\"type\":\"error\",\"code\":\"invalid_response\",\"message\":\"Codex router rejected provider stream\"}\n\n")
		return fmt.Errorf("router provider stream: %w", err)
	}
	return nil
}

type projectProviderUnavailable struct{ error }

func (e projectProviderUnavailable) Unwrap() error { return types.ErrProjectProviderUnavailable }

func writeRouterProfile(home, address string) error {
	config := fmt.Sprintf(`model_provider="router"
web_search="disabled"
[model_providers.router]
name="MindFS Router"
base_url=%q
wire_api="responses"
request_max_retries=0
stream_max_retries=0
[agents]
enabled=false
[features]
apps=false
plugins=false
hooks=false
multi_agent_v2=false
shell_tool=false
unified_exec=false
goals=false
browser_use=false
computer_use=false
image_generation=false
tool_suggest=false
sleep_tool=false
shell_snapshot=false
`, address)
	return os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0600)
}
