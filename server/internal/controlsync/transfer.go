package controlsync

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// TransferState 是主控交接的持久化状态。
//
// designate 与 quiesce 在同一次创建请求里完成，所以库里不会出现 designate
// 这一行；保留它是为了让状态机的入口与 spec 的命名一致。
type TransferState string

const (
	TransferDesignate TransferState = "designate"
	TransferQuiesce   TransferState = "quiesce"
	TransferSnapshot  TransferState = "snapshot"
	TransferStandby   TransferState = "standby"
	TransferCommit    TransferState = "commit"
	TransferDemote    TransferState = "demote"
	TransferConverged TransferState = "converged"
	TransferAborted   TransferState = "aborted"
)

var (
	ErrTransferNotFound         = errors.New("transfer_not_found")
	ErrTransferConflict         = errors.New("transfer_conflict")
	ErrTransferState            = errors.New("transfer_invalid_state")
	ErrTransferCommitted        = errors.New("transfer_already_committed")
	ErrTransferTarget           = errors.New("transfer_target_not_registered")
	ErrTransferAccount          = errors.New("transfer_account_not_bound")
	ErrTransferTargetSelf       = errors.New("transfer_target_is_self")
	ErrTransferInvalidInput     = errors.New("transfer_invalid_input")
	ErrTransferSnapshotUnstable = errors.New("transfer_snapshot_unstable")
)

// Transfer 是一次交接的完整记录。时间统一用 RFC3339Nano 的字符串落盘。
type Transfer struct {
	ID               string        `json:"id"`
	FromControllerID string        `json:"from_controller_id"`
	FromInstanceID   string        `json:"from_instance_id"`
	ToControllerID   string        `json:"to_controller_id"`
	ToInstanceID     string        `json:"to_instance_id"`
	TargetRole       string        `json:"target_role"`
	AccountIDs       []string      `json:"account_ids"`
	Generation       int64         `json:"generation"`
	State            TransferState `json:"state"`
	SnapshotRev      int64         `json:"snapshot_rev"`
	Error            string        `json:"error,omitempty"`
	CreatedAt        string        `json:"created_at"`
	UpdatedAt        string        `json:"updated_at"`
	CommittedAt      string        `json:"committed_at,omitempty"`
}

// TransferCreate 是 POST /api/control-plane/transfer 的服务侧请求。
type TransferCreate struct {
	ToControllerID string   `json:"to_controller_id"`
	ToInstanceID   string   `json:"to_instance_id"`
	TargetRole     string   `json:"target_role"`
	AccountIDs     []string `json:"account_ids"`

	// 下面三项由服务端填入，不接受外部输入。
	FromControllerID string `json:"-"`
	FromInstanceID   string `json:"-"`
}

func (r TransferCreate) Validate() error {
	if strings.TrimSpace(r.ToControllerID) == "" || strings.TrimSpace(r.ToInstanceID) == "" {
		return fmt.Errorf("%w: target identity is required", ErrTransferInvalidInput)
	}
	if r.TargetRole != "edge" && r.TargetRole != "worker" {
		return fmt.Errorf("%w: target_role must be edge or worker", ErrTransferInvalidInput)
	}
	if strings.TrimSpace(r.FromControllerID) == "" || strings.TrimSpace(r.FromInstanceID) == "" {
		return fmt.Errorf("%w: source identity is required", ErrTransferInvalidInput)
	}
	// 身份的唯一权威是 instance：同名 controller 的两个实例互转是合法的换主，
	// 同一 instance 才是自交接。
	if strings.TrimSpace(r.ToInstanceID) == strings.TrimSpace(r.FromInstanceID) {
		return fmt.Errorf("%w: cannot transfer to self", ErrTransferTargetSelf)
	}
	if len(r.AccountIDs) == 0 {
		return fmt.Errorf("%w: account_ids is empty", ErrTransferInvalidInput)
	}
	seen := map[string]bool{}
	for _, id := range r.AccountIDs {
		id = strings.TrimSpace(id)
		if id == "" || !accountKeyPattern.MatchString(id) {
			return fmt.Errorf("%w: bad account id %q", ErrTransferInvalidInput, id)
		}
		if seen[id] {
			return fmt.Errorf("%w: duplicate account id %q", ErrTransferInvalidInput, id)
		}
		seen[id] = true
	}
	return nil
}

// activeTransferStates 是仍持有冻结、且 commit 尚未发生的状态集合。
func activeTransferStates() []TransferState {
	return []TransferState{TransferQuiesce, TransferSnapshot, TransferStandby}
}

// canTransitionTo 是唯一的合法迁移表。abort 只允许在 commit 之前。
func canTransitionTo(from, to TransferState) bool {
	switch from {
	case TransferDesignate:
		return to == TransferQuiesce || to == TransferAborted
	case TransferQuiesce:
		return to == TransferSnapshot || to == TransferStandby || to == TransferAborted
	case TransferSnapshot:
		return to == TransferStandby || to == TransferAborted
	case TransferStandby:
		return to == TransferCommit || to == TransferAborted
	case TransferCommit:
		return to == TransferDemote
	case TransferDemote:
		return to == TransferConverged
	default:
		return false
	}
}

func newTransferID() (string, error) {
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("controlsync: transfer id: %w", err)
	}
	return "tr_" + hex.EncodeToString(buf), nil
}
