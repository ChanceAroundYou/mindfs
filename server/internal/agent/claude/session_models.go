package claude

import (
	"context"
	"errors"
	"log"
	"strings"

	types "mindfs/server/internal/agent/types"
)

func (s *session) resolveClaudeModelArg(model string) string {
	return ResolveClaudeModelArg(model, claudeEffectiveEnv(s.baseEnv, s.rootPath))
}

// RuntimeDefaults 报告 provider 配置解析出的默认模型：未显式传模型时实际使用的那个。
// 探针用它填充 status.DefaultModelID，避免把目录第一个模型（opus）当成默认。
func (s *session) RuntimeDefaults(context.Context) (types.RuntimeDefaults, error) {
	return types.RuntimeDefaults{Model: s.ConfiguredDefaultModel()}, nil
}

// ConfiguredDefaultModel 解析当前会话环境下的配置默认模型：
// ANTHROPIC_MODEL 显式钉住时就是它；否则用 ANTHROPIC_DEFAULT_MODEL；
// 两者都没有时返回空串，交给目录里的 default 条目表达。
func (s *session) ConfiguredDefaultModel() string {
	env := claudeEffectiveEnv(s.baseEnv, s.rootPath)
	if model := ResolveClaudeModelArg("default", env); model != "" && !strings.EqualFold(model, "default") {
		return canonicalClaudeModel(strip1MSuffix(model))
	}
	if model := strings.TrimSpace(envLookup(env, "ANTHROPIC_DEFAULT_MODEL")); model != "" {
		return canonicalClaudeModel(strip1MSuffix(model))
	}
	return ""
}

func isHiddenClaudeModel(value, displayName, description string) bool {
	joined := strings.ToLower(strings.TrimSpace(value) + " " + strings.TrimSpace(displayName) + " " + strings.TrimSpace(description))
	if strings.Contains(joined, "sonnet") && (strings.Contains(joined, "4.5") || strings.Contains(joined, "4-5")) {
		return true
	}
	return false
}

func (s *session) ListModels(ctx context.Context) (types.ModelList, error) {
	_ = ctx
	if s.client == nil {
		return types.ModelList{}, errors.New("claude session not initialized")
	}
	supported := s.client.SupportedModelsFromInit()
	models := make([]types.ModelInfo, 0, len(supported))
	for _, model := range supported {
		if isHiddenClaudeModel(model.Value, model.DisplayName, model.Description) {
			continue
		}
		models = append(models, claudeModelInfo(model))
	}
	log.Printf("[agent/claude] models.cached session=%s count=%d", s.sessionKey, len(models))
	currentModelID := ""
	if selected := strings.TrimSpace(s.model); selected != "" {
		for _, item := range models {
			if strings.TrimSpace(item.ID) == selected {
				currentModelID = strings.TrimSpace(item.ID)
				break
			}
			// Generic [1m] handling: probe advertises base without suffix, UI may hold base[1m].
			// For the Anthropic alias family compare canonical alias bases, otherwise compare stripped bases.
			if isClaudeAliasModel(selected) && isClaudeAliasModel(item.ID) {
				if resolveClaudeBaseAlias(strip1MSuffix(item.ID)) == resolveClaudeBaseAlias(strip1MSuffix(selected)) {
					currentModelID = strings.TrimSpace(item.ID)
					break
				}
			} else if strip1MSuffix(item.ID) == strip1MSuffix(selected) {
				currentModelID = strings.TrimSpace(item.ID)
				break
			}
		}
	}
	return types.ModelList{
		CurrentModelID: currentModelID,
		Models:         models,
	}, nil
}
