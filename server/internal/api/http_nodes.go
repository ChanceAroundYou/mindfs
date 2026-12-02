package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/nodeinfo"
	"mindfs/server/internal/nodes"

	"github.com/go-chi/chi/v5"
)

// rejectControlPlaneOnWorker 让运行节点不提供控制面。
//
// 控制面状态只在主节点有一份真相。允许 worker 也提供，两份配置就会各写各的
// —— 节点表分裂就是这么来的：同一台物理机器在两边的 nodes.json 里拿到不同 id。
//
// 本机 CLI 例外保留给白名单里的 CLI 路径（见 isLocalCLIPath）。模板库下线后
// 白名单里已没有控制面端点，这段豁免目前是空的保险；新增控制面 CLI 端点时
// 记得同步白名单，否则 worker 上的 CLI 直连会被守卫拦掉。
func (h *HTTPHandler) rejectControlPlaneOnWorker(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !nodeinfo.Normalize(string(h.NodeRole)).Capabilities().CanServeControlPlane() &&
			nodeinfo.IsControlPlane(r.URL.Path) &&
			// 目标端要用 relay token POST ready/abort 并轮询 GET transfer；
			// 端点自身做调用方鉴权，这里不能只按角色挡掉。
			!isTransferPath(r.URL.Path) &&
			!h.isLocalCLIRequest(r) {
			respondError(w, http.StatusForbidden, errInvalidRequest("node_is_worker"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// handleNodeInfo 回答「这台机器是谁、什么角色、提不提供前端」。
//
//	id/name 是本机自报身份（主控 home/主控，边缘取 instance_id/安装时节点名）。
//	前端用它取代过去硬编码的 local 伪节点，并据此拼 scope 键。
//	role/static 供前端决定要不要给它 UI 入口：static=false 的节点点了
//	「在新窗口打开」只会撞 403，不如入口干脆不显示。
func (h *HTTPHandler) handleNodeInfo(w http.ResponseWriter, _ *http.Request) {
	body := rolePayload(h.NodeRole)
	body["id"] = strings.TrimSpace(h.NodeID)
	body["name"] = strings.TrimSpace(h.NodeName)
	body["version"] = h.Version
	// 问的是「现在打得开页面吗」，所以与真实服务路径同源：只用镜像出页面的边缘
	// 也算 static=true，否则前端会把这个节点的「打开网页」入口藏掉。
	body["static"] = h.servingStaticDir() != ""
	respondJSON(w, http.StatusOK, body)
}

func (h *HTTPHandler) handleNodesList(w http.ResponseWriter, _ *http.Request) {
	store := h.nodesStore()
	if store == nil {
		respondJSON(w, http.StatusOK, []nodes.NodeConnection{})
		return
	}
	respondJSON(w, http.StatusOK, primaryRowFirst(h.stampSelfRole(store.List()), h.NodeID))
}

// stampSelfRole 把本进程自己的角色补到节点表对应的那一行。
//
// 主控从来不需要在 nodes.json 里给自己写 role，所以共享表里的主控行通常是空的。
// 前端只能拿跨源 /health 探针去猜，页面不在这台机器上时会漏掉角色胶囊。角色是
// 进程事实，不是节点表数据：这里只在响应里补齐，不回写共享文件，避免把一台机器
// 的配置写进所有设备的节点表。
func (h *HTTPHandler) stampSelfRole(list []nodes.NodeConnection) []nodes.NodeConnection {
	id := strings.TrimSpace(h.NodeID)
	if id == "" {
		return list
	}
	role := string(nodeinfo.Normalize(string(h.NodeRole)))
	out := make([]nodes.NodeConnection, 0, len(list))
	for _, node := range list {
		if strings.EqualFold(strings.TrimSpace(node.ID), id) && strings.TrimSpace(node.Role) == "" {
			node.Role = role
		}
		out = append(out, node)
	}
	return out
}

// nodeTakeoverEligibility 是节点管理里「接管」按钮的可用性判定。
//
// 前端能看到的只有 role 与 instanceId，而服务端还要求目标有未吊销的 relay
// 凭据（worker）或 edges 记录（edge）。两边口径不一致时按钮会亮但创建失败，
// 生产上 pc-wsl 就是这样。资格必须由主控按与 Create 相同的校验回答。
type nodeTakeoverEligibility struct {
	ID          string `json:"id"`
	Self        bool   `json:"self"`
	CanTakeOver bool   `json:"canTakeOver"`
	Reason      string `json:"reason,omitempty"`
}

const (
	takeoverReasonSelf         = "self"
	takeoverReasonController   = "controller"
	takeoverReasonNoInstance   = "no_instance"
	takeoverReasonUnknownRole  = "unknown_role"
	takeoverReasonUnregistered = "not_registered"
)

func (h *HTTPHandler) handleNodeTakeoverEligibility(w http.ResponseWriter, r *http.Request) {
	store := h.nodesStore()
	if store == nil {
		respondJSON(w, http.StatusOK, []nodeTakeoverEligibility{})
		return
	}
	selfID := strings.TrimSpace(h.NodeID)
	out := make([]nodeTakeoverEligibility, 0, len(store.List()))
	for _, node := range store.List() {
		item := nodeTakeoverEligibility{ID: node.ID}
		if selfID != "" && strings.EqualFold(strings.TrimSpace(node.ID), selfID) {
			item.Self = true
			item.Reason = takeoverReasonSelf
			out = append(out, item)
			continue
		}
		role := normalizeRemoteRole(node.Role)
		switch {
		case role == nodeinfo.RoleController:
			// 主控是交接的源，不是目标；另一行自称 controller 说明共享表里是陈旧数据。
			item.Reason = takeoverReasonController
		case role == "":
			item.Reason = takeoverReasonUnknownRole
		case strings.TrimSpace(node.InstanceID) == "":
			item.Reason = takeoverReasonNoInstance
		case h.ControlPlaneTransfers == nil:
			// 边缘本地处理时没有 transfer 服务；交给调用方回落，不伪装成可接管。
			item.Reason = takeoverReasonUnregistered
		default:
			ok, err := h.ControlPlaneTransfers.CanTarget(r.Context(), strings.TrimSpace(node.InstanceID), string(role))
			item.CanTakeOver = err == nil && ok
			if !item.CanTakeOver {
				item.Reason = takeoverReasonUnregistered
			}
		}
		out = append(out, item)
	}
	respondJSON(w, http.StatusOK, out)
}

// normalizeRemoteRole 只认节点表里显式写下的角色。空值不能按 controller
// 处理：老节点表里的远程 worker 行也可能没有 role，猜成主控会隐藏接管按钮。
func normalizeRemoteRole(raw string) nodeinfo.Role {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "worker":
		return nodeinfo.RoleWorker
	case "edge":
		return nodeinfo.RoleEdge
	case "controller", "control":
		return nodeinfo.RoleController
	default:
		return ""
	}
}

// primaryRowFirst 把本机（主控）那一行提到最前。
//
// 主控置顶是服务端的保证，不靠任何客户端自觉：边缘的 /api/nodes 被控制面代理到这里，
// 拿到的同样是主控排好的顺序。找不到本机行（普通 worker、或表里还没有这一行）时原样返回。
func primaryRowFirst(list []nodes.NodeConnection, nodeID string) []nodes.NodeConnection {
	id := strings.TrimSpace(nodeID)
	if id == "" {
		return list
	}
	for i := range list {
		if list[i].ID != id {
			continue
		}
		if i > 0 {
			row := list[i]
			copy(list[1:i+1], list[:i])
			list[0] = row
		}
		break
	}
	return list
}

// handleNodeRelayName 修改一台设备的 relay 尾名。地址基址由主控决定，用户只能改
// 最后一段；edges 表是转发路由的唯一来源，改完不需要等对方重连。
func (h *HTTPHandler) handleNodeRelayName(w http.ResponseWriter, r *http.Request) {
	store := h.nodesStore()
	if store == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("nodes store not configured"))
		return
	}
	if h.ControlSyncRelay == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("relay not configured"))
		return
	}
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	var target nodes.NodeConnection
	for _, node := range store.List() {
		if strings.EqualFold(strings.TrimSpace(node.ID), id) {
			target = node
			break
		}
	}
	instanceID := strings.TrimSpace(target.InstanceID)
	if instanceID == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("node has no device identity"))
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&body); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid relay name payload"))
		return
	}
	name := strings.TrimSpace(body.Name)
	if !controlsync.ValidRelayName(name) {
		respondError(w, http.StatusBadRequest, controlsync.ErrRelayNameInvalid)
		return
	}
	relayURL, err := h.ControlSyncRelay.RenameRelay(r.Context(), instanceID, name)
	switch {
	case err == nil:
	case errors.Is(err, controlsync.ErrRelayNameInvalid):
		respondError(w, http.StatusBadRequest, err)
	case errors.Is(err, controlsync.ErrRelayNameTaken):
		respondError(w, http.StatusConflict, err)
	case errors.Is(err, controlsync.ErrEdgeNotFound):
		respondError(w, http.StatusConflict, errInvalidRequest("node is not registered over relay"))
	default:
		respondError(w, http.StatusBadGateway, err)
	}
	if err != nil {
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"name": name, "relayUrl": relayURL})
}

func (h *HTTPHandler) handleNodesPut(w http.ResponseWriter, r *http.Request) {
	store := h.nodesStore()
	if store == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("nodes store not configured"))
		return
	}
	var payload []nodes.NodeConnection
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&payload); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid nodes payload"))
		return
	}
	// 顺序按请求数组下标落成 Order；本机（主控）行强制排第一 —— 客户端不提供顺序字段，
	// 也不允许把主控挪出首位。
	payload = primaryRowFirst(payload, h.NodeID)
	for i := range payload {
		payload[i].Order = i + 1
	}
	if conflict, taken := nodes.NameConflicts(store.List(), payload); taken {
		respondNodeNameTaken(w, conflict)
		return
	}
	if err := store.Replace(payload); err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	h.broadcastNodesChanged()
	respondJSON(w, http.StatusOK, store.List())
}

func (h *HTTPHandler) handleNodesPost(w http.ResponseWriter, r *http.Request) {
	store := h.nodesStore()
	if store == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("nodes store not configured"))
		return
	}
	var node nodes.NodeConnection
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&node); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid node payload"))
		return
	}
	// 按「写入后的整表」判重：先把它替换进当前表，再比历史数据。
	existing := store.List()
	next := make([]nodes.NodeConnection, 0, len(existing)+1)
	replaced := false
	for _, n := range existing {
		if n.ID == strings.TrimSpace(node.ID) {
			next = append(next, node)
			replaced = true
			continue
		}
		next = append(next, n)
	}
	if !replaced {
		next = append(next, node)
	}
	if conflict, taken := nodes.NameConflicts(existing, next); taken {
		respondNodeNameTaken(w, conflict)
		return
	}
	saved, err := store.Upsert(node)
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	h.broadcastNodesChanged()
	respondJSON(w, http.StatusOK, saved)
}

// handleNodesValidateName 是安装向导、设置页与 CLI 共用的查重入口。
//
// 把 trim/忽略大小写的规则收口在服务端，避免三处各写一份、结论不一致。
// 只读：不改节点表；对端不可达等错误由调用方按网络错误处理，不在这里伪装成「可用」。
func (h *HTTPHandler) handleNodesValidateName(w http.ResponseWriter, r *http.Request) {
	store := h.nodesStore()
	if store == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("nodes store not configured"))
		return
	}
	var req struct {
		Name string `json:"name"`
		// ID 是要改名的那个节点（新建时留空）：它自己不算冲突。
		ID string `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid json body"))
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("name required"))
		return
	}
	excludeID := strings.TrimSpace(req.ID)
	for _, n := range store.List() {
		if n.ID == excludeID {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(n.Name), name) {
			respondJSON(w, http.StatusOK, map[string]any{
				"available": false,
				"conflict":  map[string]any{"id": n.ID, "name": n.Name},
			})
			return
		}
	}
	respondJSON(w, http.StatusOK, map[string]any{"available": true})
}

// respondNodeNameTaken 用 409 而不是 400：名字冲突是「当前状态不允许」，
// 不是请求格式错误；前端与安装向导据此提示改名而不是报「请求无效」。
func respondNodeNameTaken(w http.ResponseWriter, conflict nodes.NodeConnection) {
	respondJSON(w, http.StatusConflict, map[string]any{
		"error": "node_name_taken",
		"conflict": map[string]any{
			"id":   conflict.ID,
			"name": conflict.Name,
		},
	})
}

func (h *HTTPHandler) handleNodesDelete(w http.ResponseWriter, r *http.Request) {
	store := h.nodesStore()
	if store == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("nodes store not configured"))
		return
	}
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	if id == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("id required"))
		return
	}
	removed, err := store.Remove(id)
	if err != nil {
		status := http.StatusBadRequest
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		}
		respondError(w, status, err)
		return
	}
	h.broadcastNodesChanged()
	respondJSON(w, http.StatusOK, removed)
}

func (h *HTTPHandler) nodesStore() *nodes.Store {
	if h == nil || h.AppContext == nil {
		return nil
	}
	return h.AppContext.Nodes
}

func (h *HTTPHandler) broadcastNodesChanged() {
	if h == nil || h.AppContext == nil {
		return
	}
	h.AppContext.GetSessionStreamHub().BroadcastAll(WSResponse{
		Type:    "nodes.changed",
		Payload: map[string]any{},
	})
}
