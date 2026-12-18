package kanban

import (
	"sort"

	"mindfs/internal/dispatch"
	"mindfs/server/internal/agent"
	claudeagent "mindfs/server/internal/agent/claude"
)

// nodeParamEnumsProvider 是取用枚举源的唯一入口。测试替换它来钉住名单口径，
// 生产走 nodeParamEnumSource（配置 + manifest）。
var nodeParamEnumsProvider = nodeParamEnumSource

// nodeParamEnumSource 组装枚举源：agent 名单来自 agents.json 的合并层，model
// 来自该 agent 的 manifest，effort / fast_service 来自 agent 侧的唯一名单。
// 读不到配置时返回空 enums —— 那等于「没有来源就不校验」，不是编一份名单。
func nodeParamEnumSource() WorkflowParamEnums {
	enums := WorkflowParamEnums{
		Efforts:       claudeagent.EffortLevels(),
		FastServices:  agent.FastServiceValues,
		Agents:        []string{NodeAgentAuto},
		ModelsByAgent: map[string][]string{},
	}
	cfg, err := agent.LoadConfig("")
	if err != nil || len(cfg.Agents) == 0 {
		return enums
	}
	for _, definition := range cfg.Agents {
		name := definition.Name
		if name == "" {
			continue
		}
		if !paramValueAllowed(enums.Agents, name) {
			enums.Agents = append(enums.Agents, name)
		}
		if models, ok := dispatch.AllowedModels(name); ok {
			enums.ModelsByAgent[name] = models
		}
	}
	// auto 由 model 决定起哪个 agent，所以它的可选模型是各 agent 清单的并集 ——
	// 没有这一档，「auto + 拼错的 model」就会一路放到执行期。
	for _, agent := range dispatch.ManifestAgents() {
		models, ok := dispatch.AllowedModels(agent)
		if !ok {
			continue
		}
		for _, model := range models {
			if !paramValueAllowed(enums.ModelsByAgent[NodeAgentAuto], model) {
				enums.ModelsByAgent[NodeAgentAuto] = append(enums.ModelsByAgent[NodeAgentAuto], model)
			}
		}
	}
	sort.Strings(enums.ModelsByAgent[NodeAgentAuto])
	return enums
}
