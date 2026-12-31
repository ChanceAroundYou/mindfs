package app

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"mindfs/internal/profile"
	"mindfs/server/internal/api"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/nodeinfo"
)

type transferCredential struct {
	token    string
	instance string
	role     string
	caFile   string
	legacy   bool // legacy control-sync token；false 表示本机 relay token
}

// transferCredentialFromActiveProfile 从启动时将要用到的 profile 读取继任者凭据。
// 只有这样才能在崩溃恢复的签名 GET 里证明「我就是这次交接的目标实例」。
func transferCredentialFromActiveProfile(store *profile.Store) (transferCredential, error) {
	var cred transferCredential
	sel, err := store.ResolveForRead("")
	if err != nil {
		return cred, err
	}
	raw, err := os.ReadFile(sel.ConfigPath)
	if err != nil {
		return cred, err
	}
	var cfg recoveryStartupConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return cred, fmt.Errorf("decode active profile config: %w", err)
	}
	role := strings.ToLower(strings.TrimSpace(cfg.Role))
	if cfg.Enrollment != nil {
		if r := strings.ToLower(strings.TrimSpace(cfg.Enrollment.Role)); r != "" {
			role = r
		}
	}
	cs := cfg.ControlSync
	if cs == nil && cfg.Enrollment != nil {
		cs = cfg.Enrollment.ControlSync
	}
	tokenFile, caFile, tokenInstance := "", "", ""
	switch role {
	case string(nodeinfo.RoleWorker):
		if cfg.Enrollment == nil || cfg.Enrollment.Relay == nil {
			return cred, errors.New("active worker profile has no relay enrollment")
		}
		tokenFile, caFile = cfg.Enrollment.Relay.TokenFile, cfg.Enrollment.Relay.CAFile
		tokenInstance = cfg.Enrollment.InstanceID
	case string(nodeinfo.RoleEdge):
		if cs != nil {
			tokenFile, caFile, tokenInstance = cs.TokenFile, cs.CAFile, cs.InstanceID
			cred.legacy = true
		}
		if tokenFile == "" && cfg.Enrollment != nil && cfg.Enrollment.Relay != nil {
			tokenFile, caFile = cfg.Enrollment.Relay.TokenFile, cfg.Enrollment.Relay.CAFile
			tokenInstance = cfg.Enrollment.InstanceID
			cred.legacy = false
		}
	default:
		return cred, fmt.Errorf("active profile role %q cannot accept a transfer", role)
	}
	cred.role = role
	cred.instance = strings.TrimSpace(tokenInstance)
	if cred.instance == "" {
		cred.instance = strings.TrimSpace(cfg.Node.ID)
	}
	if cred.instance == "" || strings.TrimSpace(tokenFile) == "" {
		return cred, errors.New("active profile has no transfer credential (instance/token_file)")
	}
	path := strings.TrimSpace(tokenFile)
	if !filepath.IsAbs(path) {
		path = filepath.Join(sel.TokenDir, path)
	}
	token, err := os.ReadFile(path)
	if err != nil {
		return cred, fmt.Errorf("read active transfer token: %w", err)
	}
	cred.token = strings.TrimSpace(string(token))
	if cred.token == "" {
		return cred, errors.New("active transfer token is empty")
	}
	if ca := strings.TrimSpace(caFile); ca != "" {
		cred.caFile = ca
		if !filepath.IsAbs(cred.caFile) {
			cred.caFile = filepath.Join(sel.TokenDir, cred.caFile)
		}
	}
	return cred, nil
}

func (a *localAdmin) transferCredential() (transferCredential, error) {
	var cred transferCredential
	switch a.role {
	case nodeinfo.RoleWorker:
		if a.opts.Relay == nil {
			return cred, fmt.Errorf("%w: worker 没有 relay 凭据", api.ErrLocalTransferBusy)
		}
		cred.token = strings.TrimSpace(a.opts.Relay.Token)
		cred.instance = strings.TrimSpace(a.opts.Relay.InstanceID)
		cred.caFile = strings.TrimSpace(a.opts.Relay.CAFile)
		cred.role = string(nodeinfo.RoleWorker)
	case nodeinfo.RoleEdge:
		cred.role = string(nodeinfo.RoleEdge)
		if a.opts.ControlSync != nil {
			cred.token = strings.TrimSpace(a.opts.ControlSync.Token)
			cred.instance = strings.TrimSpace(a.opts.ControlSync.InstanceID)
			cred.caFile = strings.TrimSpace(a.opts.ControlSync.CAFile)
			cred.legacy = cred.token != "" && cred.instance != ""
		}
		if !cred.legacy && a.opts.Relay != nil {
			cred.token = strings.TrimSpace(a.opts.Relay.Token)
			cred.instance = strings.TrimSpace(a.opts.Relay.InstanceID)
			cred.caFile = strings.TrimSpace(a.opts.Relay.CAFile)
		}
	default:
		return cred, fmt.Errorf("%w: 只有 worker/edge 可以接管主控", api.ErrLocalTransferBusy)
	}
	if cred.token == "" || cred.instance == "" {
		return cred, fmt.Errorf("%w: 本机没有可用的继任者凭据", api.ErrLocalTransferBusy)
	}
	return cred, nil
}

func (a *localAdmin) fetchTransfer(ctx context.Context, baseURL, id string, cred transferCredential) (controlsync.Transfer, error) {
	var tr controlsync.Transfer
	raw, err := a.transferHTTP(ctx, http.MethodGet, baseURL, "/api/control-plane/transfer/"+url.PathEscape(id), cred, nil, !cred.legacy, controlsync.SyncMaxBodyBytes)
	if err != nil {
		return tr, err
	}
	if err := json.Unmarshal(raw, &tr); err != nil {
		return tr, fmt.Errorf("transfer: decode: %w", err)
	}
	return tr, nil
}

type transferStatusError struct {
	status int
}

func (e *transferStatusError) Error() string {
	return fmt.Sprintf("transfer: HTTP %d", e.status)
}

// retryableTransferError 只把网络错误和 5xx / 408 / 429 视为「状态未知」。
// 4xx（例如 403 凭据被吊销、404 transfer 不存在）是确定答案，重试没有意义。
func retryableTransferError(err error) bool {
	var status *transferStatusError
	if errors.As(err, &status) {
		return status.status >= 500 || status.status == http.StatusRequestTimeout || status.status == http.StatusTooManyRequests
	}
	var netErr *url.Error
	return errors.As(err, &netErr) && !errors.Is(err, context.Canceled)
}

// abortTransferUnknown 只在 abort 明确返回 aborted（含幂等 aborted）时返回 true。
// commit 之后的 abort 必须失败，此时绝不能删本地 staging。
func (a *localAdmin) abortTransferUnknown(ctx context.Context, baseURL, id string, cred transferCredential) bool {
	raw, err := a.transferHTTP(ctx, http.MethodPost, baseURL, transferPath("abort", id), cred,
		[]byte(`{"reason":"target unknown state"}`), !cred.legacy, controlsync.SyncMaxBodyBytes)
	if err != nil {
		return false
	}
	var tr controlsync.Transfer
	if err := json.Unmarshal(raw, &tr); err != nil || !isAbortedTransfer(tr.State) {
		return false
	}
	return true
}

func (a *localAdmin) pollTransfer(ctx context.Context, baseURL, id string, cred transferCredential) (controlsync.Transfer, error) {
	var last controlsync.Transfer
	retryDelay := transferPollRetryMin
	for {
		tr, err := a.fetchTransfer(ctx, baseURL, id, cred)
		if err != nil {
			if !retryableTransferError(err) {
				return last, err
			}
			select {
			case <-ctx.Done():
				return last, fmt.Errorf("transfer %s 等待 commit 超时: %w", id, ctx.Err())
			case <-time.After(retryDelay):
			}
			if retryDelay < transferPollRetryMax {
				retryDelay *= 2
				if retryDelay > transferPollRetryMax {
					retryDelay = transferPollRetryMax
				}
			}
			continue
		}
		retryDelay = transferPollRetryMin
		last = tr
		if isCommittedTransfer(tr.State) || isAbortedTransfer(tr.State) {
			return tr, nil
		}
		select {
		case <-ctx.Done():
			return last, fmt.Errorf("transfer %s 等待 commit 超时: %w", id, ctx.Err())
		case <-time.After(transferPollStep):
		}
	}
}

func isCommittedTransfer(state controlsync.TransferState) bool {
	switch state {
	case controlsync.TransferCommit, controlsync.TransferDemote, controlsync.TransferConverged:
		return true
	default:
		return false
	}
}

func isAbortedTransfer(state controlsync.TransferState) bool {
	return state == controlsync.TransferAborted
}

func (a *localAdmin) fetchSnapshot(ctx context.Context, baseURL, id string, cred transferCredential) (controlsync.ControlPlaneSnapshot, []byte, string, error) {
	var snap snapshotEnvelope
	q := url.Values{"role": {cred.role}, "base_rev": {"0"}, "transfer_id": {id}}
	path := "/api/control-sync/snapshot?" + q.Encode()
	raw, err := a.transferHTTP(ctx, http.MethodGet, baseURL, path, cred, nil, true, transferSnapshotMaxBodyBytes)
	if err != nil {
		return snap.ControlPlaneSnapshot, nil, "", err
	}
	if err := json.Unmarshal(raw, &snap); err != nil {
		return snap.ControlPlaneSnapshot, nil, "", fmt.Errorf("transfer: decode snapshot: %w", err)
	}
	computed, err := controlsync.SnapshotHash(snap.ControlPlaneSnapshot)
	if err != nil {
		return snap.ControlPlaneSnapshot, nil, "", err
	}
	if snap.SnapshotHash == "" || computed != snap.SnapshotHash {
		return snap.ControlPlaneSnapshot, nil, "", fmt.Errorf("%w: transfer: snapshot hash mismatch", api.ErrLocalTransferInvalid)
	}
	if snap.SchemaVersion != controlsync.SyncSchemaVersion {
		return snap.ControlPlaneSnapshot, nil, "", fmt.Errorf("%w: transfer: snapshot schema %d", api.ErrLocalTransferInvalid, snap.SchemaVersion)
	}
	return snap.ControlPlaneSnapshot, raw, snap.ControlSyncToken, nil
}

// transferHTTP 按调用方凭据选择签名口径：
// relay token 签名 query（与 verifyRelaySignature 对齐），legacy control-sync token
// 签名原始 body（与 VerifySyncRequest 对齐）。两者都不能把 token 写进日志。
func (a *localAdmin) transferHTTP(ctx context.Context, method, baseURL, path string, cred transferCredential, body []byte, signQuery bool, maxBody int) ([]byte, error) {
	client, err := transferHTTPClient(cred)
	if err != nil {
		return nil, err
	}
	return a.transferHTTPWithClient(ctx, method, baseURL, path, cred, body, signQuery, maxBody, client)
}

func (a *localAdmin) transferHTTPWithClient(ctx context.Context, method, baseURL, path string, cred transferCredential, body []byte, signQuery bool, maxBody int, client *http.Client) ([]byte, error) {
	target, err := url.Parse(strings.TrimRight(baseURL, "/") + path)
	if err != nil {
		return nil, fmt.Errorf("transfer: bad url: %w", err)
	}
	payload := body
	if signQuery {
		payload = []byte(target.RawQuery)
	}
	var reader io.Reader
	if len(body) > 0 {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target.String(), reader)
	if err != nil {
		return nil, err
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	if err := controlsync.SignSyncRequest(req, cred.token, cred.instance, payload, time.Now()); err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("transfer: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, int64(maxBody)+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxBody {
		return nil, fmt.Errorf("%w: transfer: %s %s response exceeds %d bytes", api.ErrLocalTransferInvalid, method, path, maxBody)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &transferStatusError{status: resp.StatusCode}
	}
	return raw, nil
}

// transferHTTPClient 遵循继任者启动时已配好的主控 CA；自签证书的边缘/worker 不能
// 因为客户端用系统根而把交接卡在 TLS 握手。
func transferHTTPClient(cred transferCredential) (*http.Client, error) {
	roots, err := x509.SystemCertPool()
	if err != nil || roots == nil {
		roots = x509.NewCertPool()
	}
	if ca := strings.TrimSpace(cred.caFile); ca != "" {
		pem, err := os.ReadFile(ca)
		if err != nil {
			return nil, fmt.Errorf("transfer: read ca file: %w", err)
		}
		if !roots.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("transfer: ca file has no certificates: %s", ca)
		}
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	return &http.Client{Timeout: transferHTTPTimeout, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, nil
}

func normalizeControllerURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("controller_url 不是合法 URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", errors.New("controller_url 必须是 http/https")
	}
	if u.Host == "" || u.User != nil {
		return "", errors.New("controller_url 缺少主机或带了凭据")
	}
	return strings.TrimRight(raw, "/"), nil
}

func transferPath(action, id string) string {
	return "/api/control-plane/transfer/" + url.PathEscape(id) + "/" + action
}

func (a *localAdmin) transferManifestPath() string {
	return transferManifestPathFor(a.store)
}

func transferManifestPathFor(store *profile.Store) string {
	return filepath.Join(store.ProfilesDir(), transferManifestName)
}
