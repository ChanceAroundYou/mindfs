package api

import (
	"net/http"
	"sort"
	"strings"
	"sync"

	"mindfs/server/internal/nodeinfo"

)

// ControllerTransferGuard 是进程级的冻结/降级状态。多个账户的 handler 共享一个
// 实例：commit 之后旧的权威进程不能靠另一个账户的路由绕过降级。
type ControllerTransferGuard struct {
	mu sync.RWMutex

	frozen     bool
	transferID string
	accounts   map[string]bool

	demoted     bool
	demotedID   string
	demotedCtrl string
	demotedInst string

	conflicts map[string]bool
}

func NewControllerTransferGuard() *ControllerTransferGuard {
	return &ControllerTransferGuard{accounts: map[string]bool{}, conflicts: map[string]bool{}}
}

func (g *ControllerTransferGuard) Freeze(id string, accounts []string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.frozen = true
	g.transferID = id
	g.accounts = map[string]bool{}
	for _, account := range accounts {
		g.accounts[account] = true
	}
}

func (g *ControllerTransferGuard) Unfreeze(id string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.transferID != "" && g.transferID != id {
		return
	}
	g.frozen = false
	g.transferID = ""
	g.accounts = map[string]bool{}
}

// BlockAccounts 标记启动 claim 失败的账户：这些账户的权威控制面读写都回 409。
func (g *ControllerTransferGuard) BlockAccounts(accounts []string) {
	if g == nil || len(accounts) == 0 {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.conflicts == nil {
		g.conflicts = map[string]bool{}
	}
	for _, account := range accounts {
		g.conflicts[account] = true
	}
}

// Demote 一旦置位不可复位：重启进程才算重新成为候选 controller。
func (g *ControllerTransferGuard) Demote(id, controllerID, instanceID string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.demoted = true
	g.demotedID = id
	g.demotedCtrl = controllerID
	g.demotedInst = instanceID
}

type guardState struct {
	frozen      bool
	transferID  string
	accounts    map[string]bool
	demoted     bool
	demotedID   string
	demotedCtrl string
	demotedInst string
	conflicts   map[string]bool
	conflictIDs []string
}

func (g *ControllerTransferGuard) state() guardState {
	g.mu.RLock()
	defer g.mu.RUnlock()
	accounts := make(map[string]bool, len(g.accounts))
	for account := range g.accounts {
		accounts[account] = true
	}
	conflicts := make(map[string]bool, len(g.conflicts))
	var conflictIDs []string
	for account := range g.conflicts {
		conflicts[account] = true
		conflictIDs = append(conflictIDs, account)
	}
	sort.Strings(conflictIDs)
	return guardState{
		frozen: g.frozen, transferID: g.transferID, accounts: accounts,
		demoted: g.demoted, demotedID: g.demotedID,
		demotedCtrl: g.demotedCtrl, demotedInst: g.demotedInst,
		conflicts: conflicts, conflictIDs: conflictIDs,
	}
}

// Demoted 给启动自检与测试读取；不接受外部清除。
func (g *ControllerTransferGuard) Demoted() bool {
	if g == nil {
		return false
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.demoted
}

func isTransferPath(path string) bool {
	return path == "/api/control-plane/transfer" || strings.HasPrefix(path, "/api/control-plane/transfer/")
}

func isControlSyncPath(path string) bool {
	return path == "/api/control-sync" || strings.HasPrefix(path, "/api/control-sync/")
}

func isControlPlaneWrite(r *http.Request) bool {
	// 只读白名单：未知/自定义方法（COPY 等）按写处理，避免新动词悄悄穿过冻结。
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	default:
		return true
	}
}

// Middleware 冻结期间只拦控制面写：读、数据面、/local/* 与 transfer 自身路由继续。
// 降级后连控制面 GET 也拒绝，但数据面与本机管理面照常。
func (g *ControllerTransferGuard) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if g == nil {
			next.ServeHTTP(w, r)
			return
		}
		path := r.URL.Path
		if isLocalManagementPath(path) || isLocalCLIPath(r) {
			next.ServeHTTP(w, r)
			return
		}
		if !nodeinfo.IsControlPlane(path) && !isControlSyncPath(path) {
			next.ServeHTTP(w, r)
			return
		}
		st := g.state()
		if st.demoted && !(r.Method == http.MethodGet && isTransferPath(path)) {
			respondJSON(w, http.StatusConflict, map[string]any{
				"error":         "controller_demoted",
				"transfer_id":   st.demotedID,
				"controller_id": st.demotedCtrl,
				"instance_id":   st.demotedInst,
			})
			return
		}
		// 交接路由自身必须可达：启动 claim 冲突正是需要显式 takeover 的场景，
		// 冲突态若把 POST /api/control-plane/transfer 挡住，恢复路径就不存在了。
		if len(st.conflictIDs) > 0 && !isTransferPath(path) {
			write := isControlPlaneWrite(r)
			// 被改对象可能来自路径或全局表，user= 不可信；写一律挡。
			// 复制面的 GET（head/changes）与 bindings 读要放行，否则单账户冲突会
			// 让所有 edge 的复制链断掉。
			replicationRead := isControlSyncPath(path) && !write
			bindingsRead := r.Method == http.MethodGet && path == "/api/control-plane/bindings"
			if write || (!replicationRead && !bindingsRead) {
				account := strings.TrimSpace(r.URL.Query().Get("user"))
				if write || account == "" || st.conflicts[account] {
					respondJSON(w, http.StatusConflict, map[string]any{
						"error":    "controller_conflict",
						"accounts": st.conflictIDs,
					})
					return
				}
			}
		}
		if st.frozen && isControlPlaneWrite(r) && !isTransferPath(path) {
			// ?user= 不能作为放行依据：PUT /api/users/u1?user=u_other 改的是 u1。
			// 交接期间所有控制面写（含 control-sync push）统一冻结。
			respondJSON(w, http.StatusLocked, map[string]any{
				"error":       "control_plane_quiesced",
				"transfer_id": st.transferID,
			})
			return
		}
		next.ServeHTTP(w, r)
	})
}
