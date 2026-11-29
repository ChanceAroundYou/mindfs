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
	"log"
	"net"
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
	"mindfs/server/internal/update"
)

// 目标端接管主控的本地流程。旧主控只提供签名 HTTP 端点；所有会改变本机身份的
// 动作（staging、导入、激活、重启）都在回环管理面这里完成。
//
// 关键顺序：POST ready 之后只写 staging 与 pending manifest，绝不激活 profile；
// 只有轮询看到 committed 并把决定落盘之后才 Install + ImportSnapshot + Activate。
// 进程在任意一步崩溃，启动时 RecoverTransfer 只读 manifest 就能继续或清理。

const (
	transferManifestName = ".transfer-manifest.json"
	transferStageDirName = ".transfer"
	transferSnapshotFile = "snapshot.json"
	transferConfigFile   = "config.json"
	transferTokenFile    = "control.token"

	transferDecisionCommitted = "committed"
	transferDecisionAborted   = "aborted"

	transferDefaultWait = 120 * time.Second
	transferPollStep    = 2 * time.Second
	transferHTTPTimeout = 15 * time.Second
	// 快照可以包含全部账户的口令 hash 与历史记录，8 MiB 的通用同步上限不够。
	transferSnapshotMaxBodyBytes = 64 << 20
	transferPollRetryMin         = 250 * time.Millisecond
	transferPollRetryMax         = 2 * time.Second
)

type transferManifest struct {
	Version       int    `json:"version"`
	TransferID    string `json:"transfer_id"`
	Profile       string `json:"profile"`
	ControllerID  string `json:"controller_id"`
	InstanceID    string `json:"instance_id"`
	TargetRole    string `json:"target_role"`
	ControllerURL string `json:"controller_url"`
	SnapshotHash  string `json:"snapshot_hash"`
	Generation    int64  `json:"generation"`
	HeadRev       int64  `json:"head_rev"`
	Staged        bool   `json:"staged"`
	Decision      string `json:"decision,omitempty"`
	Applied       bool   `json:"applied,omitempty"`
	UpdatedAt     string `json:"updated_at"`
}

type transferCredential struct {
	token    string
	instance string
	role     string
	caFile   string
	legacy   bool // legacy control-sync token；false 表示本机 relay token
}

type snapshotEnvelope struct {
	controlsync.ControlPlaneSnapshot
	ControlSyncToken string `json:"control_sync_token,omitempty"`
}

// AcceptTransfer 实现 POST /local/api/transfer/accept。
func (a *localAdmin) AcceptTransfer(ctx context.Context, req api.LocalTransferAcceptRequest) (api.LocalTransferAcceptResult, error) {
	a.transferMu.Lock()
	defer a.transferMu.Unlock()

	result := api.LocalTransferAcceptResult{
		TransferID: strings.TrimSpace(req.TransferID),
	}
	if a == nil || a.store == nil || strings.TrimSpace(a.store.Root) == "" {
		return result, errors.New("transfer: profile store unavailable")
	}
	if a.profile.Explicit {
		return result, fmt.Errorf("%w: 显式 -config 启动的实例不能接受交接", api.ErrLocalTransferBusy)
	}
	if !req.Force && a.busy != nil && a.busy() {
		return result, fmt.Errorf("%w: 当前有正在进行的回合", api.ErrLocalTransferBusy)
	}
	baseURL, err := normalizeControllerURL(req.ControllerURL)
	if err != nil {
		return result, fmt.Errorf("%w: %v", api.ErrLocalTransferInvalid, err)
	}
	cred, err := a.transferCredential()
	if err != nil {
		return result, err
	}
	wait := transferDefaultWait
	if req.WaitSeconds > 0 {
		wait = time.Duration(req.WaitSeconds) * time.Second
	}
	if wait > 10*time.Minute {
		wait = 10 * time.Minute
	}

	manifestPath := a.transferManifestPath()
	manifest, err := readTransferManifest(manifestPath)
	if err != nil {
		return result, err
	}
	if manifest != nil && manifest.TransferID != result.TransferID {
		if !req.Force {
			return result, fmt.Errorf("%w: 已有未完成的交接 %s", api.ErrLocalTransferBusy, manifest.TransferID)
		}
		if err := cleanupTransfer(a.store, manifest); err != nil {
			return result, err
		}
		manifest = nil
	}

	if manifest != nil && manifest.Decision == transferDecisionCommitted {
		// 旧主控已经降级；重跑本地收尾不需要也不应该再问它。
		if err := a.applyCommitted(ctx, manifest); err != nil {
			return result, err
		}
		if err := cleanupTransfer(a.store, manifest); err != nil {
			return result, err
		}
		logTransferApplied(manifest.Profile)
		result.Profile = manifest.Profile
		result.State = transferDecisionCommitted
		result.Generation = manifest.Generation
		result.HeadRev = manifest.HeadRev
		return a.finishRestart(result)
	}

	var tr controlsync.Transfer
	if manifest != nil && manifest.Staged {
		tr.ID = manifest.TransferID
		tr.ToControllerID = manifest.ControllerID
		tr.ToInstanceID = manifest.InstanceID
		tr.TargetRole = manifest.TargetRole
		tr.Generation = manifest.Generation
		tr.State = controlsync.TransferStandby
		result.Profile = manifest.Profile
	} else {
		tr, err = a.fetchTransfer(ctx, baseURL, result.TransferID, cred)
		if err != nil {
			return result, err
		}
		if tr.ID != result.TransferID || tr.ToInstanceID != cred.instance || tr.TargetRole != cred.role {
			return result, fmt.Errorf("%w: transfer 目标实例或角色不匹配", api.ErrLocalTransferInvalid)
		}
		profileName := strings.TrimSpace(req.Profile)
		if profileName == "" {
			profileName = transferProfileName(tr.ToControllerID, tr.ToInstanceID)
		}
		if err := profile.ValidateName(profileName); err != nil {
			return result, fmt.Errorf("%w: profile 名非法: %v", api.ErrLocalTransferInvalid, err)
		}
		snap, snapRaw, issuedToken, err := a.fetchSnapshot(ctx, baseURL, result.TransferID, cred)
		if err != nil {
			return result, err
		}
		// 快照里的 generation 是交接前的当前水位；transfer.Generation 是 commit
		// 后要推进到的下一代。两者可以相差一，但不能出现快照比目标代还新。
		if snap.Generation > tr.Generation {
			return result, fmt.Errorf("%w: snapshot generation %d > transfer %d", api.ErrLocalTransferInvalid, snap.Generation, tr.Generation)
		}
		token := strings.TrimSpace(issuedToken)
		if token == "" {
			token = cred.token
		}
		if token == "" {
			return result, fmt.Errorf("%w: 没有可用的 control-sync token", api.ErrLocalTransferInvalid)
		}
		if err := a.stageTransfer(profileName, tr, snapRaw, snap, token, baseURL, result.TransferID, cred); err != nil {
			return result, err
		}
		result.Profile = profileName
		manifest, err = readTransferManifest(manifestPath)
		if err != nil || manifest == nil {
			if err == nil {
				err = errors.New("transfer manifest missing after staging")
			}
			return result, err
		}
		if _, err := a.transferHTTP(ctx, http.MethodPost, baseURL, transferPath("ready", result.TransferID), cred, nil, !cred.legacy, controlsync.SyncMaxBodyBytes); err != nil {
			return result, err
		}
	}

	pollCtx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	tr, pollErr := a.pollTransfer(pollCtx, baseURL, result.TransferID, cred)
	if pollErr != nil {
		// 只有旧主控明确 aborted，或我们确知未 commit 且 abort 成功时才允许清理。
		// 网络断开 / 5xx / 超时之后状态未知：commit 可能已经发生，删 staging
		// 会把继任者永久卡在「旧主控已降级、本机没有导入快照」的状态。
		knownAborted := isAbortedTransfer(tr.State)
		if !knownAborted && !isCommittedTransfer(tr.State) {
			knownAborted = a.abortTransferUnknown(ctx, baseURL, result.TransferID, cred)
		}
		if knownAborted {
			if manifest != nil {
				if err := cleanupTransfer(a.store, manifest); err != nil {
					return result, fmt.Errorf("%w: %v", api.ErrLocalTransferRetryable, err)
				}
			}
			result.State = string(controlsync.TransferAborted)
			return result, nil
		}
		log.Printf("[transfer] transfer %s state unknown after poll error; staging kept, retry accept: %v", result.TransferID, pollErr)
		return result, fmt.Errorf("%w: %v", api.ErrLocalTransferRetryable, pollErr)
	}
	result.State = string(tr.State)
	result.Generation = tr.Generation
	result.HeadRev = manifest.HeadRev
	if isAbortedTransfer(tr.State) {
		if manifest != nil {
			if err := cleanupTransfer(a.store, manifest); err != nil {
				return result, err
			}
		}
		return result, nil
	}
	if !isCommittedTransfer(tr.State) {
		return result, fmt.Errorf("transfer %s ended in state %s", result.TransferID, tr.State)
	}
	manifest.Decision = transferDecisionCommitted
	manifest.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	if err := writeTransferManifest(manifestPath, manifest); err != nil {
		return result, err
	}
	if err := a.applyCommitted(ctx, manifest); err != nil {
		return result, err
	}
	if err := cleanupTransfer(a.store, manifest); err != nil {
		return result, err
	}
	logTransferApplied(manifest.Profile)
	return a.finishRestart(result)
}

// RecoverTransfer 在启动解析 profile 之前运行。manifest 有明确决定时按决定收尾；
// 没有决定（进程在 POST ready 之后、写决定之前崩溃）时拿当前激活 profile 的凭据
// 去旧主控查一次真实状态：只有 commit/abort 才动本机身份，active 或查不到都保持。
func RecoverTransfer(ctx context.Context, configDir string) (bool, error) {
	configDir = strings.TrimSpace(configDir)
	if configDir == "" {
		return false, nil
	}
	store := profile.NewStore(configDir)
	path := transferManifestPathFor(store)
	manifest, err := readTransferManifest(path)
	if err != nil || manifest == nil {
		return false, err
	}
	switch manifest.Decision {
	case transferDecisionAborted:
		return true, cleanupTransfer(store, manifest)
	case transferDecisionCommitted:
		return recoverCommittedTransfer(ctx, store, manifest)
	default:
		return recoverUndecidedTransfer(ctx, store, path, manifest)
	}
}

func recoverCommittedTransfer(ctx context.Context, store *profile.Store, manifest *transferManifest) (bool, error) {
	a := &localAdmin{store: store}
	if err := a.applyCommitted(ctx, manifest); err != nil {
		active := activeProfileName(store)
		log.Printf("[transfer] recovery of %s failed: 身份未变（仍为 profile %q），需人工重试: %v", manifest.TransferID, active, err)
		return true, fmt.Errorf("transfer: 身份未变（当前 profile %q），需人工重试: %w", active, err)
	}
	logTransferApplied(manifest.Profile)
	return true, cleanupTransfer(store, manifest)
}

func activeProfileName(store *profile.Store) string {
	sel, err := store.ResolveForRead("")
	if err != nil {
		return "<unknown>"
	}
	if sel.Name == "" {
		return "<default>"
	}
	return sel.Name
}

func recoverUndecidedTransfer(ctx context.Context, store *profile.Store, path string, manifest *transferManifest) (bool, error) {
	cred, err := transferCredentialFromActiveProfile(store)
	if err != nil {
		// 凭据读不到不能当作 abort，也不能删 staging；保持原身份让运维重新 accept。
		log.Printf("[transfer] recovery: cannot load active credentials for %s; identity unchanged: %v", manifest.TransferID, err)
		return false, nil
	}
	if manifest.TransferID == "" || manifest.InstanceID != cred.instance || manifest.TargetRole != cred.role {
		log.Printf("[transfer] recovery: staged transfer %s does not match active %s/%s; identity unchanged", manifest.TransferID, cred.instance, cred.role)
		return false, nil
	}
	baseURL, err := normalizeControllerURL(manifest.ControllerURL)
	if err != nil {
		log.Printf("[transfer] recovery: bad controller_url in manifest %s; identity unchanged: %v", manifest.TransferID, err)
		return false, nil
	}
	a := &localAdmin{store: store}
	tr, err := a.fetchTransfer(ctx, baseURL, manifest.TransferID, cred)
	if err != nil {
		log.Printf("[transfer] recovery: cannot query %s for %s; identity unchanged, retry needed: %v", baseURL, manifest.TransferID, err)
		return false, nil
	}
	if tr.ID != manifest.TransferID || tr.ToInstanceID != cred.instance || tr.TargetRole != cred.role {
		log.Printf("[transfer] recovery: %s no longer targets active %s/%s; identity unchanged", manifest.TransferID, cred.instance, cred.role)
		return false, nil
	}
	switch {
	case isAbortedTransfer(tr.State):
		return true, cleanupTransfer(store, manifest)
	case isCommittedTransfer(tr.State):
		decided := *manifest
		decided.Decision = transferDecisionCommitted
		decided.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		if err := writeTransferManifest(path, &decided); err != nil {
			return true, err
		}
		return recoverCommittedTransfer(ctx, store, &decided)
	default:
		// standby / quiesce / snapshot 都还没有 commit；本机保持原身份。
		log.Printf("[transfer] recovery: %s is still %s; identity unchanged", manifest.TransferID, tr.State)
		return false, nil
	}
}

// recoveryStartupConfig 只读取本机当前身份所需的最小配置集合，避免把完整
// startupConfig 从 cli/cmd 拖进 server/app（那会造成反向依赖）。
type recoveryStartupConfig struct {
	Role string `json:"role"`
	Node struct {
		ID string `json:"id"`
	} `json:"node"`
	ControlSync *struct {
		InstanceID string `json:"instance_id"`
		TokenFile  string `json:"token_file"`
		CAFile     string `json:"ca_file"`
	} `json:"control_sync"`
	Enrollment *struct {
		InstanceID  string `json:"instance_id"`
		Role        string `json:"role"`
		ControlSync *struct {
			InstanceID string `json:"instance_id"`
			TokenFile  string `json:"token_file"`
			CAFile     string `json:"ca_file"`
		} `json:"control_sync"`
		Relay *struct {
			TokenFile string `json:"token_file"`
			CAFile    string `json:"ca_file"`
		} `json:"relay"`
	} `json:"enrollment"`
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
	client, err := transferHTTPClient(cred)
	if err != nil {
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
	return &http.Client{Timeout: transferHTTPTimeout, Transport: transport}, nil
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

func (a *localAdmin) stageTransfer(profileName string, tr controlsync.Transfer, snapRaw []byte, snap controlsync.ControlPlaneSnapshot, token string, baseURL string, id string, cred transferCredential) error {
	dir := filepath.Join(a.store.ProfileDir(profileName), transferStageDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("transfer: create staging dir: %w", err)
	}
	config, err := transferControllerConfig(a.currentConfig(), tr.ToControllerID, tr.ToInstanceID, filepath.Join(a.store.ProfileDir(profileName), "control_sync.token"))
	if err != nil {
		return err
	}
	if warning := transferAddrWarning(a.currentConfig()); warning != "" {
		log.Print(warning)
	}
	trRaw, err := json.Marshal(tr)
	if err != nil {
		return err
	}
	for name, payload := range map[string][]byte{
		transferSnapshotFile: snapRaw,
		transferConfigFile:   config,
		transferTokenFile:    []byte(token + "\n"),
		"transfer.json":      trRaw,
	} {
		if err := writePrivateFile(filepath.Join(dir, name), payload); err != nil {
			return err
		}
	}
	manifest := transferManifest{
		Version:       1,
		TransferID:    id,
		Profile:       profileName,
		ControllerID:  tr.ToControllerID,
		InstanceID:    tr.ToInstanceID,
		TargetRole:    tr.TargetRole,
		ControllerURL: baseURL,
		SnapshotHash:  snap.SnapshotHash,
		Generation:    tr.Generation,
		HeadRev:       snap.HeadRev,
		Staged:        true,
		UpdatedAt:     time.Now().UTC().Format(time.RFC3339Nano),
	}
	_ = cred
	return writeTransferManifest(a.transferManifestPath(), &manifest)
}

func (a *localAdmin) currentConfig() []byte {
	if a.profile.ConfigPath == "" {
		return nil
	}
	raw, err := os.ReadFile(a.profile.ConfigPath)
	if err != nil {
		return nil
	}
	return raw
}

// transferAddrWarning 显式提示晋升后继承的监听地址。保留源 addr 是为了让
// 运维在 accept 前后看到的入口一致；但源若绑全网卡，控制面会随之暴露，不能静默。
func transferAddrWarning(base []byte) string {
	var doc struct {
		Addr string `json:"addr"`
	}
	if len(base) == 0 || json.Unmarshal(base, &doc) != nil {
		return ""
	}
	addr := strings.TrimSpace(doc.Addr)
	host := addr
	if h, _, err := net.SplitHostPort(addr); err == nil {
		host = h
	}
	if host != "0.0.0.0" && host != "::" && host != "[::]" {
		return ""
	}
	return fmt.Sprintf("[transfer] WARNING: staged controller keeps source addr %q; control-plane UI/API will listen on all interfaces after activation; set addr to a loopback/private address in the staged config before restarting if that is not intended", addr)
}

// transferControllerConfig 在当前节点本地配置上改写身份段，保留 agent/router 等
// 与本机有关的配置。enrollment.relay 必须删除：controller 不能再拨出中继。
func transferControllerConfig(base []byte, controllerID, instanceID, tokenPath string) ([]byte, error) {
	doc := map[string]json.RawMessage{}
	if len(base) > 0 {
		if err := json.Unmarshal(base, &doc); err != nil {
			return nil, fmt.Errorf("transfer: decode current config: %w", err)
		}
	}
	id := strings.TrimSpace(controllerID)
	if id == "" {
		id = strings.TrimSpace(instanceID)
	}
	rawID, err := json.Marshal(id)
	if err != nil {
		return nil, err
	}
	doc["role"] = json.RawMessage(`"controller"`)
	delete(doc, "enrollment")
	node := map[string]json.RawMessage{}
	if raw, ok := doc["node"]; ok {
		_ = json.Unmarshal(raw, &node)
	}
	node["id"] = rawID
	if _, ok := node["name"]; !ok {
		rawName, _ := json.Marshal(id)
		node["name"] = rawName
	}
	rawNode, err := json.Marshal(node)
	if err != nil {
		return nil, err
	}
	doc["node"] = rawNode
	cs, err := json.Marshal(map[string]any{
		"enabled":     true,
		"role":        "primary",
		"instance_id": strings.TrimSpace(instanceID),
		"token_file":  tokenPath,
	})
	if err != nil {
		return nil, err
	}
	doc["control_sync"] = cs
	return json.MarshalIndent(doc, "", "  ")
}

func (a *localAdmin) applyCommitted(ctx context.Context, manifest *transferManifest) error {
	if manifest == nil || !manifest.Staged || manifest.TransferID == "" || manifest.Profile == "" {
		return fmt.Errorf("%w: 交接 manifest 不完整", api.ErrLocalTransferInvalid)
	}
	stage := filepath.Join(a.store.ProfileDir(manifest.Profile), transferStageDirName)
	config, err := os.ReadFile(filepath.Join(stage, transferConfigFile))
	if err != nil {
		return fmt.Errorf("transfer: read staged config: %w", err)
	}
	token, err := os.ReadFile(filepath.Join(stage, transferTokenFile))
	if err != nil {
		return fmt.Errorf("transfer: read staged token: %w", err)
	}
	snapRaw, err := os.ReadFile(filepath.Join(stage, transferSnapshotFile))
	if err != nil {
		return fmt.Errorf("transfer: read staged snapshot: %w", err)
	}
	var snap controlsync.ControlPlaneSnapshot
	if err := json.Unmarshal(snapRaw, &snap); err != nil {
		return fmt.Errorf("transfer: decode staged snapshot: %w", err)
	}
	computed, err := controlsync.SnapshotHash(snap)
	if err != nil {
		return err
	}
	if computed != manifest.SnapshotHash || snap.SnapshotHash != manifest.SnapshotHash {
		return fmt.Errorf("%w: staged snapshot hash mismatch", api.ErrLocalTransferInvalid)
	}

	profileDir := a.store.ProfileDir(manifest.Profile)
	if err := ensureTransferProfile(a.store, manifest.Profile, config, token); err != nil {
		return err
	}
	db, err := controlsync.Open(filepath.Join(profileDir, "control_sync.db"))
	if err != nil {
		return err
	}
	defer db.Close()
	if err := db.Migrate(ctx); err != nil {
		return fmt.Errorf("transfer: migrate imported state: %w", err)
	}
	_, err = db.ImportSnapshot(ctx, snap, controlsync.ImportSnapshotOptions{
		SelfControllerID:    manifest.ControllerID,
		SelfInstanceID:      manifest.InstanceID,
		CommittedGeneration: manifest.Generation,
		Discard:             true,
	})
	if err != nil {
		return fmt.Errorf("transfer: import snapshot: %w", err)
	}
	if err := a.store.Activate(manifest.Profile); err != nil {
		return fmt.Errorf("transfer: activate profile: %w", err)
	}
	manifest.Applied = true
	manifest.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	return writeTransferManifest(a.transferManifestPath(), manifest)
}

// ensureTransferProfile 允许崩溃发生在「写了一半」的位置：config 与 token 必须
// 要么都不存在（整份 Install），要么都存在且内容一致。只有其中一个文件时直接
// 补写缺失的那个，否则下一次启动会拿着没有 token 的 controller 配置起来。
func ensureTransferProfile(store *profile.Store, name string, config, token []byte) error {
	configPath := store.ConfigPath(name)
	tokenPath := filepath.Join(store.ProfileDir(name), "control_sync.token")
	files := map[string][]byte{configPath: config, tokenPath: token}
	present := map[string]bool{}
	for path, want := range files {
		existing, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("transfer: inspect %s: %w", path, err)
		}
		if !bytes.Equal(existing, want) {
			return fmt.Errorf("%w: %s 已存在且内容不同", api.ErrLocalTransferInvalid, path)
		}
		present[path] = true
	}
	if !present[configPath] && !present[tokenPath] {
		if err := store.Install(name, config, token); err != nil {
			return fmt.Errorf("transfer: install profile: %w", err)
		}
		return nil
	}
	for path, want := range files {
		if present[path] {
			continue
		}
		// 这里写的是 staging 里已经校验过 hash 的内容，不是外部输入。
		if err := writePrivateFile(path, want); err != nil {
			return err
		}
	}
	return nil
}

func (a *localAdmin) finishRestart(result api.LocalTransferAcceptResult) (api.LocalTransferAcceptResult, error) {
	if a.restartSelf == nil {
		result.RequiresManual = true
		return result, nil
	}
	strategy, err := a.restartSelf()
	result.RestartStrategy = strategy
	if errors.Is(err, update.ErrManualRestartRequired) {
		// 交接本身已经完成；需要人工重启不是失败，否则调用方会误以为身份没切过去。
		result.RequiresManual = true
		return result, nil
	}
	if err != nil {
		return result, fmt.Errorf("transfer: restart: %w", err)
	}
	result.Restarting = true
	return result, nil
}

func cleanupTransfer(store *profile.Store, manifest *transferManifest) error {
	if manifest == nil || manifest.Profile == "" {
		return nil
	}
	stage := filepath.Join(store.ProfileDir(manifest.Profile), transferStageDirName)
	if err := os.RemoveAll(stage); err != nil {
		return fmt.Errorf("transfer: remove staging: %w", err)
	}
	if err := os.Remove(transferManifestPathFor(store)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("transfer: remove manifest: %w", err)
	}
	return nil
}

func readTransferManifest(path string) (*transferManifest, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("transfer: read manifest: %w", err)
	}
	var m transferManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("transfer: decode manifest: %w", err)
	}
	if m.Version != 1 {
		return nil, fmt.Errorf("%w: unknown manifest version %d", api.ErrLocalTransferInvalid, m.Version)
	}
	return &m, nil
}

func writeTransferManifest(path string, m *transferManifest) error {
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return writePrivateFile(path, raw)
}

func writePrivateFile(path string, payload []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("transfer: create dir %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".tmp-")
	if err != nil {
		return fmt.Errorf("transfer: temp file in %s: %w", dir, err)
	}
	name := tmp.Name()
	committed := false
	defer func() {
		_ = tmp.Close()
		if !committed {
			_ = os.Remove(name)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	if _, err := tmp.Write(payload); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	committed = true
	return nil
}

func transferProfileName(controllerID, instanceID string) string {
	for _, candidate := range []string{controllerID, instanceID} {
		name := strings.ToLower(strings.TrimSpace(candidate))
		var b strings.Builder
		for _, r := range name {
			switch {
			case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
				b.WriteRune(r)
			default:
				b.WriteByte('-')
			}
		}
		clean := strings.Trim(b.String(), "-")
		if clean == "" {
			continue
		}
		if len(clean) > 32 {
			clean = strings.Trim(clean[:32], "-")
		}
		if profile.ValidateName(clean) == nil {
			return clean
		}
	}
	return ""
}

func logTransferApplied(profileName string) {
	log.Printf("[transfer] committed snapshot applied to profile %q", profileName)
}
