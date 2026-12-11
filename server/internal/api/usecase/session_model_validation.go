package usecase

import (
	"fmt"
	"strings"

	"mindfs/internal/dispatch"
	agenttypes "mindfs/server/internal/agent/types"
)

// claudeValidationModelParts splits the optional [1m] suffix off a selector.
// Alias canonicalization itself is delegated to dispatch.CanonicalAlias, the
// single alias table shared with the dispatch manifests; the session side must
// not keep a second copy.
func claudeValidationModelParts(model string) (base string, longContext bool) {
	trimmed := strings.TrimSpace(model)
	if len(trimmed) >= 4 && strings.EqualFold(trimmed[len(trimmed)-4:], "[1m]") {
		return strings.TrimSpace(trimmed[:len(trimmed)-4]), true
	}
	return trimmed, false
}

func canonicalClaudeModelForValidate(model string) string {
	base, longContext := claudeValidationModelParts(model)
	if base == "" {
		return ""
	}
	canonical := dispatch.CanonicalAlias(base)
	if longContext {
		return canonical + "[1m]"
	}
	return canonical
}

func claudeModelBaseForValidate(model string) string {
	base, _ := claudeValidationModelParts(model)
	if base == "" {
		return ""
	}
	if strings.EqualFold(base, "default") {
		return "default"
	}
	return dispatch.CanonicalAlias(base)
}

// claudeLongContextNotAllowed mirrors the per-entry AllowLongContext flag of the
// dispatch claude manifest. Family aliases support [1m]; a full id the manifest
// marks short-context only must be rejected here as well, otherwise the session
// accepts a model the workflow/dispatch guard refuses to run. Unknown ids
// (custom models) keep the provider's own contract.
func claudeLongContextNotAllowed(model string) bool {
	base, longContext := claudeValidationModelParts(model)
	if !longContext || dispatch.IsModelAlias(base) {
		return false
	}
	entry, ok := dispatch.ResolveHarnessModel("claude", base)
	return ok && !entry.AllowLongContext
}

func (s *Service) validateAgentModel(agentName, model string) error {
	agentName = strings.TrimSpace(agentName)
	model = strings.TrimSpace(model)
	if agentName == "" || model == "" || s.Registry == nil {
		return nil
	}
	prober := s.Registry.GetProber()
	if prober == nil {
		return nil
	}
	status, ok := prober.GetStatus(agentName)
	if !ok || len(status.Models) == 0 {
		return nil
	}
	// 自定义模型只存在于 preferences 并合入 /api/agents 的目录，prober 状态里没有它们。
	// 校验必须看到同一份目录，否则界面能选中的模型会在发送时被这里拒绝。
	models := status.Models
	if prefs := s.Registry.GetPreferences(); prefs != nil {
		models = withCustomModels(models, prefs.AgentCustomModels(agentName))
	}
	return validateModelAgainstModels(agentName, model, models)
}

func withCustomModels(models []agenttypes.ModelInfo, custom []string) []agenttypes.ModelInfo {
	if len(custom) == 0 {
		return models
	}
	seen := make(map[string]struct{}, len(models)+len(custom))
	for _, item := range models {
		seen[strings.TrimSpace(item.ID)] = struct{}{}
	}
	out := append([]agenttypes.ModelInfo(nil), models...)
	for _, id := range custom {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, agenttypes.ModelInfo{ID: id, Name: id})
	}
	return out
}

func validateModelAgainstModels(agentName, model string, models []agenttypes.ModelInfo) error {
	// default 是「交给 harness 自动选」的通用哨兵，不是具体模型；目录里没有
	// 对应条目并不代表 harness 不支持它。
	if strings.EqualFold(strings.TrimSpace(model), "default") {
		return nil
	}
	isClaude := strings.EqualFold(agentName, "claude")
	if isClaude {
		model = canonicalClaudeModelForValidate(model)
	}
	for _, item := range models {
		candidate := strings.TrimSpace(item.ID)
		if isClaude {
			candidate = canonicalClaudeModelForValidate(candidate)
		}
		if candidate == model {
			if isClaude && claudeLongContextNotAllowed(model) {
				continue
			}
			return nil
		}
		// 1M suffix is an explicit user toggle, not a separate model entry.
		// Prober advertises base ids without [1m] (both Anthropic aliases and generic provider ids like glm-*/deepseek-*),
		// so base and base[1m] are the same model — except for a manifest entry
		// that does not allow the long-context suffix.
		if isClaude && claudeModelBaseForValidate(candidate) != "" && claudeModelBaseForValidate(candidate) == claudeModelBaseForValidate(model) && !claudeLongContextNotAllowed(model) {
			return nil
		}
	}
	supported := make([]string, 0, len(models))
	for i, item := range models {
		if i >= 12 {
			break
		}
		if id := strings.TrimSpace(item.ID); id != "" {
			supported = append(supported, id)
		}
	}
	return fmt.Errorf("model %q is not supported by agent %q (supported models: %s)", model, agentName, strings.Join(supported, ", "))
}
