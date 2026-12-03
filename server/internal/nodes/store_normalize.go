package nodes

import (
	"sort"
	"strings"

)

func normalize(in []NodeConnection) []NodeConnection {
	out := make([]NodeConnection, 0, len(in))
	seen := map[string]struct{}{}
	for _, n := range in {
		n.ID = strings.TrimSpace(n.ID)
		n.Name = strings.TrimSpace(n.Name)
		n.URL = strings.TrimSpace(strings.TrimRight(n.URL, "/"))
		n.Color = strings.TrimSpace(n.Color)
		n.RelayURL = strings.TrimSpace(strings.TrimRight(n.RelayURL, "/"))
		n.InstanceID = strings.TrimSpace(n.InstanceID)
		n.Role = normalizeConnectionRole(n.Role)
		// 旧实现把 relay 地址发布成 ID=relay:<slug> 的独立节点行，同一台机器于是出现两个节点。
		// 现在 relay 是节点上的 relayUrl 字段；遗留的 relay:* 行直接丢弃，隧道重连后按新方案重建。
		if strings.HasPrefix(n.ID, "relay:") {
			continue
		}
		if n.ID == "" || n.Name == "" || (n.URL == "" && n.RelayURL == "") {
			continue
		}
		if _, ok := seen[n.ID]; ok {
			continue
		}
		seen[n.ID] = struct{}{}
		out = append(out, n)
	}
	return mergeByInstance(out)
}

func normalizeConnectionRole(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "controller", "control":
		return "controller"
	case "worker":
		return "worker"
	case "edge":
		return "edge"
	default:
		return ""
	}
}

// rolesMergeable 允许旧数据（role 为空）继续按 instanceId 合并，
// 但两个已确认且不同的角色必须保持独立：同一个 instanceId 上的 worker 行
// 不能吞掉 edge 的 relay 通道。
func rolesMergeable(a, b string) bool {
	left, right := normalizeConnectionRole(a), normalizeConnectionRole(b)
	return left == "" || right == "" || left == right
}

func instanceMergeIndex(rows []NodeConnection, node NodeConnection) int {
	// 先找角色完全一致的，再退回「任一侧未知」的旧数据。
	for i := range rows {
		if rows[i].InstanceID == node.InstanceID && normalizeConnectionRole(rows[i].Role) != "" &&
			normalizeConnectionRole(rows[i].Role) == normalizeConnectionRole(node.Role) {
			return i
		}
	}
	for i := range rows {
		if rows[i].InstanceID == node.InstanceID && rolesMergeable(rows[i].Role, node.Role) {
			return i
		}
	}
	return -1
}

// mergeByInstance 把共享同一非空 InstanceID 的节点行合并成一行：保留直连 URL，
// 把 relay 兜底与颜色/Remote 并过去。「直连行」与「relay-only 行」因此收敛成同一台机器的一行。
func mergeByInstance(in []NodeConnection) []NodeConnection {
	out := make([]NodeConnection, 0, len(in))
	for _, n := range in {
		if n.InstanceID == "" {
			out = append(out, n)
			continue
		}
		i := instanceMergeIndex(out, n)
		if i < 0 {
			out = append(out, n)
			continue
		}
		prim := &out[i]
		relay := prim.RelayURL
		if relay == "" {
			relay = n.RelayURL
		}
		if prim.URL == "" && n.URL != "" {
			// 直连那一行胜出：换成它的地址/名字，但把已记下的 relay 与颜色/Remote 带上。
			remote := prim.Remote || n.Remote
			color := n.Color
			if color == "" {
				color = prim.Color
			}
			role := n.Role
			if role == "" {
				role = prim.Role
			}
			n.RelayURL = relay
			n.Color = color
			n.Role = role
			n.Remote = remote
			*prim = n
			continue
		}
		prim.RelayURL = relay
		if prim.Role == "" {
			prim.Role = n.Role
		}
		if prim.Color == "" {
			prim.Color = n.Color
		}
		if prim.Order == 0 {
			prim.Order = n.Order
		}
		prim.Remote = prim.Remote || n.Remote
	}
	return out
}

// sortByOrder 按 Order 升序稳定排序；Order==0 的旧行排在有序行之后并保持原相对顺序。
func sortByOrder(in []NodeConnection) []NodeConnection {
	sort.SliceStable(in, func(i, j int) bool {
		a, b := in[i].Order, in[j].Order
		if (a == 0) != (b == 0) {
			return b == 0
		}
		return a < b
	})
	return in
}

// NameConflicts 判定一次整表写入是否**新引入**了重名（trim + 忽略大小写）。
//
// 语义按「只拒绝新增/改名的冲突，不强行修历史数据」定：
//   - 同一对 id 在 existing 里就已经同名并存 → 是历史数据，放行；
//   - 其余任何两个不同 id 同名 → 拒绝，返回其中后一个作为冲突提示。
//
// 为什么按整表比较而不是逐条 upsert：前端保存节点表走 PUT（整表替换），
// 逐条检查会被整体替换绕过。
func NameConflicts(existing, incoming []NodeConnection) (NodeConnection, bool) {
	fold := func(s string) string { return strings.ToLower(strings.TrimSpace(s)) }
	existingNames := make(map[string]string, len(existing))
	for _, n := range existing {
		existingNames[n.ID] = fold(n.Name)
	}
	historicallyPaired := func(a, b string) bool {
		nameA, okA := existingNames[a]
		nameB, okB := existingNames[b]
		return okA && okB && nameA != "" && nameA == nameB
	}

	groups := map[string][]NodeConnection{}
	for _, n := range incoming {
		key := fold(n.Name)
		if key == "" {
			continue
		}
		groups[key] = append(groups[key], n)
	}
	for _, group := range groups {
		for i := 0; i < len(group); i++ {
			for j := i + 1; j < len(group); j++ {
				if historicallyPaired(group[i].ID, group[j].ID) {
					continue
				}
				return group[j], true
			}
		}
	}
	return NodeConnection{}, false
}
