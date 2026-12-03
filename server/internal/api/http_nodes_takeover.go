package api

import (
	"net/http"
	"strings"

	"mindfs/server/internal/nodeinfo"
	"mindfs/server/internal/nodes"

)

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
