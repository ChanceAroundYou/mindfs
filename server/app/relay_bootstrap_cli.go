package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"mindfs/server/internal/controlsync"
)

// IssueLocalBootstrapRelay uses the controller's existing signed enrollment
// protocol. It never sends the controller credential to a non-loopback host.
func IssueLocalBootstrapRelay(ctx context.Context, client *http.Client, baseURL, tokenDir, instance, name string, ttlHours int) (string, error) {
	u, err := url.Parse(baseURL)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("bootstrap requires a direct IPv4 loopback controller")
	}
	if !controlsync.ValidRelayName(name) || strings.TrimSpace(instance) == "" || ttlHours < 1 || ttlHours > 720 {
		return "", errors.New("invalid bootstrap name, instance or ttl")
	}
	if !filepath.IsAbs(tokenDir) {
		return "", errors.New("invalid controller token directory")
	}
	token, err := os.ReadFile(filepath.Join(tokenDir, "control_sync.token"))
	if err != nil {
		return "", fmt.Errorf("read controller credential: %w", err)
	}
	body, err := json.Marshal(map[string]any{"instance_id": instance, "name": name, "role": "worker", "ttl_hours": ttlHours})
	if err != nil {
		return "", err
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/api/enrollment/tokens"
	u.RawPath = ""
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := controlsync.SignSyncRequest(req, string(token), "cli-bootstrap", body, time.Now()); err != nil {
		return "", err
	}
	// Bootstrap must connect to loopback directly, never via a proxy or redirect.
	hc := http.Client{Timeout: 15 * time.Second}
	if client != nil && client.Timeout > 0 {
		hc.Timeout = client.Timeout
	}
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	expected := u.Host
	hc.Transport = &http.Transport{Proxy: nil, DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != expected {
			return nil, errors.New("bootstrap redirected away from controller")
		}
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}}
	resp, err := hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("bootstrap request failed; outcome may be unknown: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		return "", fmt.Errorf("bootstrap request rejected: HTTP %d", resp.StatusCode)
	}
	var result struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&result); err != nil || result.Token == "" {
		return "", errors.New("bootstrap response invalid; issued token may be lost")
	}
	return result.Token, nil
}
