// Package nodeinfo describes what a single MindFS instance is responsible for.
//
// 一个 mindfs 实例同时有两类职责：
//
//   - 控制面（control）：账户表、偏好、提示词、工作流库、节点表、WebPush 订阅、
//     应用更新。**全局只应有一份真相**，由主节点持有。
//   - 数据面（worker 也要有）：项目列表、会话库、任务库、文件读写、git、agent
//     进程池、定时任务。这些天然按机器分，每台机器各一份是对的。
//
// 两类混在一起、每台机器都完整跑一遍，是控制面副本漂移的根源（同一个物理节点在
// 两边拿到不同 id、工作流库两边各有一半）。本包只做一件事：声明「这台机器是什么角色」，
// 以及「哪些路径属于控制面」，供路由层拒绝越权请求。
package nodeinfo

import "strings"

// Role 是节点角色。零值（""）等价于 RoleController，保证不配置就是改造前的行为。
type Role string

const (
	// RoleController 是主控：serve 前端 + 权威控制面 + 数据面 + relay hub。默认值。
	RoleController Role = "controller"
	// RoleWorker 是执行节点：只提供数据面，可选拨出 relay。控制面端点与静态资源一律 403。
	RoleWorker Role = "worker"
	// RoleEdge 是边控：serve 前端 + 控制面副本/代理 + 数据面，可选拨出 relay。
	// 主控不在线时靠本地副本继续工作，也可被提升为 controller。
	RoleEdge Role = "edge"

	// RoleControl 是改造前的旧值，等价于 RoleController。仅用于读取存量配置。
	// Deprecated: 新代码使用 RoleController。
	RoleControl Role = "control"
)

// Capabilities 是一台机器按角色拿到的一组能力。
//
// 路由层、启动装配和前端展示都应以能力为准，不要散落地比较 Role 字符串：
// 三角色下「不是 worker」不再等价于「是主控」，而 edge 同时具备页面、
// 控制面副本与代理三种身份。
type Capabilities struct {
	ServesUI                  bool // 提供完整前端
	AuthoritativeControlPlane bool // 控制面真相在本机
	MirrorsControlPlane       bool // 持有可离线工作的控制面副本
	ProxiesControlPlane       bool // 在线时把控制面请求转发给 controller
	ServesDataPlane           bool // 项目/会话/任务/文件/agent 池
	RunsRelayHub              bool // 接受其他节点拨入的 relay 隧道
	DialsRelay                bool // 可以拨出 relay 隧道（是否启用另看配置）
	AcceptsEnrollment         bool // 可以签发节点 token、登记 worker/edge
	CanHostControlSync        bool // 允许装配 control_sync（controller/edge）
	CanBePromoted             bool // 可被提升为 controller
	PromotionNeedsSnapshot    bool // 提升前必须先拉取控制面快照（worker）
}

// Capabilities 返回该角色的能力矩阵。零值与未知值按 controller 处理。
func (r Role) Capabilities() Capabilities {
	switch Normalize(string(r)) {
	case RoleWorker:
		return Capabilities{
			ServesDataPlane:        true,
			DialsRelay:             true,
			CanBePromoted:          true,
			PromotionNeedsSnapshot: true,
		}
	case RoleEdge:
		return Capabilities{
			ServesUI:            true,
			MirrorsControlPlane: true,
			ProxiesControlPlane: true,
			ServesDataPlane:     true,
			DialsRelay:          true,
			CanHostControlSync:  true,
			CanBePromoted:       true,
		}
	default:
		return Capabilities{
			ServesUI:                  true,
			AuthoritativeControlPlane: true,
			ServesDataPlane:           true,
			RunsRelayHub:              true,
			AcceptsEnrollment:         true,
			CanHostControlSync:        true,
		}
	}
}

// CanServeControlPlane 表示本机是否应该暴露控制面路由。
// controller 是权威，edge 持有副本并在离线时兜底，worker 一律不暴露。
func (c Capabilities) CanServeControlPlane() bool {
	return c.AuthoritativeControlPlane || c.MirrorsControlPlane || c.ProxiesControlPlane
}

// Normalize 把外部输入（命令行 flag / 启动配置 JSON）收敛成合法角色。
// 未知值一律回落到 RoleController —— 猜错成 worker 会让节点丧失全部 UI，
// 猜错成 controller 只是多提供几个没人用的端点，前者危险得多。
func Normalize(value string) Role {
	switch Role(strings.ToLower(strings.TrimSpace(value))) {
	case RoleWorker:
		return RoleWorker
	case RoleEdge:
		return RoleEdge
	default:
		return RoleController
	}
}

// EffectiveRole 合并节点角色与 control_sync 子角色。
//
// 改造前的边控端配置是 node.role=control + control_sync.role=edge；
// 新配置可以直接写 role=edge。两种写法必须归一到同一个角色。
func EffectiveRole(nodeRole, controlSyncRole string) Role {
	role := Normalize(nodeRole)
	if role == RoleController && strings.EqualFold(strings.TrimSpace(controlSyncRole), "edge") {
		return RoleEdge
	}
	return role
}

// IsWorker 判断是否执行节点。零值按 controller 处理（向后兼容）。
func (r Role) IsWorker() bool { return Normalize(string(r)) == RoleWorker }

// IsController 判断是否主控。
func (r Role) IsController() bool { return Normalize(string(r)) == RoleController }

// IsEdge 判断是否边控。
func (r Role) IsEdge() bool { return Normalize(string(r)) == RoleEdge }

// controlPlanePrefixes 是「只有主节点才提供」的路径前缀。
//
// 刻意**不含**数据面（/api/dirs、/api/sessions、/api/tasks、/api/tree、/api/file、
// /api/git/*）、/health、/ws：worker 照常提供这些，否则它无法执行任何任务。
//
// 同样**不含** agent 配置类端点（/api/agents、/api/agent-config、
// /api/agent-api-providers、/api/agents/*）：它们改的是**本机 agent 运行时**，
// 不是全局控制面，worker 需要它们才能跑任务。
var controlPlanePrefixes = []string{
	"/api/auth",
	"/api/users",
	"/api/preferences",
	// 置顶：权威只在主节点。worker 上读写自己的置顶表会让同一份数据按机器分片，
	// 正是这次要消灭的形状（见 internal/pins 的包注释）。
	"/api/pins",
	"/api/prompts",
	"/api/workflows",
	"/api/web-push",
	"/api/nodes",
	"/api/node-info",
	"/api/token-station",
	"/api/app/update",
	// 只有主控代发卡片；飞书入口与点击回传留在 worker 本地（数据面）。
	"/api/channels/feishu/relay",
	// 账户级 controller 绑定：只有权威控制面能读/claim。副本 proxied 时仍能经
	// 代理到主控访问，但 worker/edge 直连本机必须被拒。
	"/api/control-plane",
}

// ControlPlanePrefixes 返回控制面前缀表（副本，调用方改它不影响包内状态）。
func ControlPlanePrefixes() []string {
	out := make([]string, len(controlPlanePrefixes))
	copy(out, controlPlanePrefixes)
	return out
}

// IsControlPlane 判断一个（已剥掉部署前缀的）请求路径是否属于控制面。
//
// 用「路径段前缀」而不是裸字符串前缀：/api/users 与 /api/users-and-more 这类
// 不存在，但 /api/preferences 与 /api/preferences-extra 会。段边界比字符串前缀严谨。
func IsControlPlane(path string) bool {
	path = strings.TrimSpace(path)
	if path == "" {
		return false
	}
	for _, prefix := range controlPlanePrefixes {
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
}
