package kanban

import (
	"strings"
	"time"
)

// ---- 配置 ----

type RouterMode string

const (
	RouterModeOff        RouterMode = "off"
	RouterModeShadow     RouterMode = "shadow"
	RouterModeRoute      RouterMode = "route"
	RouterModeCoordinate RouterMode = "coordinate"
)

const (
	defaultRouterAgent  = "claude"
	defaultRouterEffort = "low"
	// Router 回合的实测量级：冷进程 + 读 brief 常常 30–45s，20s 会把正常回合
	// 掐成 fallback（2026-11-14 shadow 26 条样本 p50 34.3s / p95 41.7s）。
	defaultRouterTurnTimeout = 90 * time.Second
	defaultRouterIdleClose   = 30 * time.Minute
	defaultRouterMaxSay      = 3
	defaultRouterMaxActions  = 6
	defaultRouterMaxBytes    = 8192
)

// RouterSelection 指定同一回合使用的适配器、模型和推理强度。
type RouterSelection struct {
	Agent  string `json:"agent"`
	Model  string `json:"model"`
	Effort string `json:"effort"`
}

// RouterTuning 只包含在回合之间可替换的参数。模式、授权和监管开关不在此处。
type RouterTuning struct {
	Task                   RouterSelection
	Agent, Model, Effort   string
	TurnTimeout, IdleClose time.Duration
}

// RouterConfig 是运行节点本地配置（config.json 的 router 段 + flags）。
// 它不是控制面偏好：同一账户在不同节点可以有不同的 Router 开关。
type RouterConfig struct {
	Task                       RouterSelection
	LiveTuning                 func() (RouterTuning, bool) `json:"-"`
	Mode                       RouterMode
	Agent                      string
	Model                      string
	LocalNodeID, LocalNodeName string // Router 审批卡绑定的本机执行节点
	Effort                     string
	FastService                string `json:"-"` // Project main only, never a task or reviewer default.
	TurnTimeout                time.Duration
	IdleClose                  time.Duration
	MaxSay                     int
	MaxActions                 int
	MaxBytes                   int
	// RootModes 按 root ID 覆盖全局 Mode。root ID 是项目 basename，跨节点稳定。
	RootModes map[string]RouterMode
	// Supervision 是主动监管开关与预算（S0 观测 / S1 影子 / S2 有限执行）。
	Supervision RouterSupervisionConfig
}

// Normalized 把所有空串/未知值收敛成可执行语义：
//   - Mode 未知 -> off（未配置与显式关闭行为一致）；
//   - Agent/Effort 空 -> 默认值；
//   - 时长/上限 <=0 -> 默认值；
//   - RootModes 里的未知值 -> off，空键丢弃。
func (c RouterConfig) Normalized() RouterConfig {
	c.Mode = normalizeRouterMode(c.Mode)
	if c.Agent = strings.TrimSpace(c.Agent); c.Agent == "" {
		c.Agent = defaultRouterAgent
	}
	c.Model = strings.TrimSpace(c.Model)
	if c.Effort = strings.TrimSpace(c.Effort); c.Effort == "" {
		c.Effort = defaultRouterEffort
	}
	if c.TurnTimeout <= 0 {
		c.TurnTimeout = defaultRouterTurnTimeout
	}
	if c.IdleClose <= 0 {
		c.IdleClose = defaultRouterIdleClose
	}
	if c.MaxSay <= 0 {
		c.MaxSay = defaultRouterMaxSay
	}
	if c.MaxActions <= 0 {
		c.MaxActions = defaultRouterMaxActions
	}
	if c.MaxBytes <= 0 {
		c.MaxBytes = defaultRouterMaxBytes
	}
	if len(c.RootModes) > 0 {
		roots := make(map[string]RouterMode, len(c.RootModes))
		for rootID, mode := range c.RootModes {
			rootID = strings.TrimSpace(rootID)
			if rootID == "" {
				continue
			}
			roots[rootID] = normalizeRouterMode(mode)
		}
		c.RootModes = roots
	} else {
		c.RootModes = nil
	}
	c.Supervision = c.Supervision.Normalized()
	return c
}

// WithAgentOverride 返回本轮实际使用的 Router 配置。显式选择 Agent 时以它为准；
// 换到另一个 Agent 时清空 Model/Effort，避免把默认 Agent 的模型档套过去。
func (c RouterConfig) WithAgentOverride(agent string) RouterConfig {
	return c.WithSelection(agent, "", "")
}

// WithSelection 应用本轮显式选择的 Agent / 模型 / Effort。同 Agent 换模型或
// 换 Effort 都必须生效（这正是「只切一个档位没效果」的根因）；模型或 Agent
// 变化时先清空旧的 Effort，再让显式 Effort 覆盖，避免把旧档位套到新目标上。
// 空字段表示沿用当前配置。
func (c RouterConfig) WithSelection(agent, model, effort string) RouterConfig {
	agent = strings.TrimSpace(agent)
	model = strings.TrimSpace(model)
	effort = strings.TrimSpace(effort)
	if model != "" && model != c.Model {
		c.Model = model
		c.Effort = ""
	}
	if agent != "" && agent != c.Agent {
		c.Agent = agent
		c.FastService = ""
		if model == "" {
			c.Model = ""
		}
		c.Effort = ""
	}
	if effort != "" {
		c.Effort = effort
	}
	return c
}

// ModeForRoot 先查 RootModes，再回落 Mode，最后回落 off。
func (c RouterConfig) ModeForRoot(rootID string) RouterMode {
	rootID = strings.TrimSpace(rootID)
	if rootID != "" && c.RootModes != nil {
		if mode, ok := c.RootModes[rootID]; ok {
			return normalizeRouterMode(mode)
		}
	}
	return normalizeRouterMode(c.Mode)
}

func normalizeRouterMode(mode RouterMode) RouterMode {
	switch RouterMode(strings.ToLower(strings.TrimSpace(string(mode)))) {
	case RouterModeShadow:
		return RouterModeShadow
	case RouterModeRoute:
		return RouterModeRoute
	case RouterModeCoordinate:
		return RouterModeCoordinate
	default:
		return RouterModeOff
	}
}

// taskRouterConfig selects the task adapter after reading one live snapshot.
// Project dialogs and worker dispatch retain their own model and tool policies.
func (s *Service) taskRouterConfig() RouterConfig {
	c := s.RouterConfig().Normalized()
	if t := c.Task; t.Agent != "" {
		c.Agent, c.Model = t.Agent, t.Model
		if t.Effort != "" {
			c.Effort = t.Effort
		}
	}
	return c
}
