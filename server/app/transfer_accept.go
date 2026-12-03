package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"mindfs/internal/profile"
	"mindfs/server/internal/api"
	"mindfs/server/internal/controlsync"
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
