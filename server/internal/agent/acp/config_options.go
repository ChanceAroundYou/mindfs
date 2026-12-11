package acp

import (
	"strings"

	types "mindfs/server/internal/agent/types"

	acpsdk "github.com/coder/acp-go-sdk"
)

func cloneConfigOptions(options []acpsdk.SessionConfigOption) []acpsdk.SessionConfigOption {
	if len(options) == 0 {
		return nil
	}
	return append([]acpsdk.SessionConfigOption(nil), options...)
}

func findSelectConfigOption(options []acpsdk.SessionConfigOption, category acpsdk.SessionConfigOptionCategory) (acpsdk.SessionConfigOptionSelect, bool) {
	for _, option := range options {
		if option.Select == nil || option.Select.Category == nil {
			continue
		}
		if *option.Select.Category == category {
			return *option.Select, true
		}
	}
	return acpsdk.SessionConfigOptionSelect{}, false
}

func hasSelectConfigOption(options []acpsdk.SessionConfigOption, category acpsdk.SessionConfigOptionCategory) bool {
	_, ok := findSelectConfigOption(options, category)
	return ok
}

func configOptionCurrentValue(options []acpsdk.SessionConfigOption, category acpsdk.SessionConfigOptionCategory) string {
	option, ok := findSelectConfigOption(options, category)
	if !ok {
		return ""
	}
	return strings.TrimSpace(string(option.CurrentValue))
}

// mapModelConfigOptions 由模型选择项构造前端模型列表。
//
// tierTiers 由 modelTierEfforts 从 tier-suffixed availableModels 归纳而来：
// agy 这类 harness 把档位编进模型变体 id（claude-opus-5-5-high），而模型选择项
// 只暴露基名（claude-opus-5-5）。不带这层归纳时每个模型都拿不到自己的档位，
// 前端只能回退到 agent 级全量档位，于是给 opus 也列出它并不支持的 xhigh/max。
func mapModelConfigOptions(options []acpsdk.SessionConfigOption, tierTiers map[string][]string) types.ModelList {
	option, ok := findSelectConfigOption(options, acpsdk.SessionConfigOptionCategoryModel)
	if !ok {
		return types.ModelList{}
	}
	models := make([]types.ModelInfo, 0)
	sessionSupportsEffort := hasSelectConfigOption(options, acpsdk.SessionConfigOptionCategoryThoughtLevel)
	for _, value := range flattenSelectOptions(option.Options) {
		id := strings.TrimSpace(string(value.Value))
		if id == "" {
			continue
		}
		info := types.ModelInfo{
			ID:            id,
			Name:          firstNonEmpty(strings.TrimSpace(value.Name), id),
			Description:   stringPtrValue(value.Description),
			SupportEffort: sessionSupportsEffort,
		}
		if tiers := tierTiers[id]; len(tiers) > 0 {
			info.Efforts = orderedThoughtLevels(tiers)
			info.SupportEffort = true
		} else if len(tierTiers) > 0 {
			// 该 harness 用 tier 变体枚举档位；某个基名没有任何变体就是完全不支持档位
			//（agy 的 orchestrator 模型即如此），不能再由回退逻辑补出档位。
			info.SupportEffort = false
		}
		models = append(models, info)
	}
	return types.ModelList{
		CurrentModelID: strings.TrimSpace(string(option.CurrentValue)),
		Models:         models,
	}
}

// modelTierEfforts 把 ACP 的 tier-suffixed availableModels（如 gemini-4-neon-xhigh）
// 归纳成「基模型 id -> 档位集合」。基名不带档位，所以不会与基名变体自相冲突。
func modelTierEfforts(state *acpsdk.SessionModelState) map[string][]string {
	if state == nil || len(state.AvailableModels) == 0 {
		return nil
	}
	result := map[string][]string{}
	for _, model := range state.AvailableModels {
		id := strings.TrimSpace(string(model.ModelId))
		if id == "" {
			continue
		}
		base, tier := splitThoughtLevelSuffix(id)
		if tier == "" {
			continue
		}
		result[base] = appendUniqueString(result[base], tier)
	}
	return result
}

// splitThoughtLevelSuffix 拆出 id 末尾的 -<tier>；不是已知档位后缀则原样返回。
func splitThoughtLevelSuffix(id string) (string, string) {
	lower := strings.ToLower(id)
	for _, tier := range thoughtLevelOrder {
		suffix := "-" + tier
		if strings.HasSuffix(lower, suffix) {
			return id[:len(id)-len(suffix)], tier
		}
	}
	return id, ""
}

// orderedThoughtLevels 按 low→ultra 的标准顺序过滤并去重给定档位。
func orderedThoughtLevels(tiers []string) []string {
	present := map[string]struct{}{}
	for _, tier := range tiers {
		if value := strings.ToLower(strings.TrimSpace(tier)); value != "" {
			present[value] = struct{}{}
		}
	}
	out := make([]string, 0, len(present))
	for _, tier := range thoughtLevelOrder {
		if _, ok := present[tier]; ok {
			out = append(out, tier)
		}
	}
	return out
}

// thoughtLevelOrder 是档位从低到高的规范顺序，供排序与「最高档」选择使用。
var thoughtLevelOrder = []string{"low", "medium", "high", "xhigh", "max", "ultra"}

func appendUniqueString(values []string, value string) []string {
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}

// selectOptionValues 取出一个 select 选项当前可取的字符串值。
func selectOptionValues(option acpsdk.SessionConfigOptionSelect) []string {
	values := make([]string, 0)
	for _, value := range flattenSelectOptions(option.Options) {
		if id := strings.TrimSpace(string(value.Value)); id != "" {
			values = append(values, id)
		}
	}
	return values
}

// resolveThoughtLevel 把请求的档位收敛到当前模型实际可取的集合：可取则原样返回，
// 不可取则映射到该模型支持的最高档，避免 agent 以 -32602 拒绝整个请求。
func resolveThoughtLevel(option acpsdk.SessionConfigOptionSelect, requested string) string {
	requested = strings.TrimSpace(requested)
	values := selectOptionValues(option)
	if requested == "" || len(values) == 0 {
		return requested
	}
	for _, value := range values {
		if strings.EqualFold(value, requested) {
			return value
		}
	}
	best := values[0]
	bestRank := thoughtLevelRank(best)
	for _, value := range values[1:] {
		if rank := thoughtLevelRank(value); rank >= bestRank {
			best = value
			bestRank = rank
		}
	}
	return best
}

func thoughtLevelRank(value string) int {
	value = strings.ToLower(strings.TrimSpace(value))
	for index, tier := range thoughtLevelOrder {
		if tier == value {
			return index + 1
		}
	}
	return 0
}

func mapModeConfigOptions(options []acpsdk.SessionConfigOption) types.ModeList {
	option, ok := findSelectConfigOption(options, acpsdk.SessionConfigOptionCategoryMode)
	if !ok {
		return types.ModeList{}
	}
	modes := make([]types.ModeInfo, 0)
	for _, value := range flattenSelectOptions(option.Options) {
		id := strings.TrimSpace(string(value.Value))
		if id == "" {
			continue
		}
		modes = append(modes, types.ModeInfo{
			ID:          id,
			Name:        firstNonEmpty(strings.TrimSpace(value.Name), id),
			Description: stringPtrValue(value.Description),
		})
	}
	return types.ModeList{
		CurrentModeID: strings.TrimSpace(string(option.CurrentValue)),
		Modes:         modes,
	}
}

func flattenSelectOptions(options acpsdk.SessionConfigSelectOptions) []acpsdk.SessionConfigSelectOption {
	if options.Ungrouped != nil {
		return append([]acpsdk.SessionConfigSelectOption(nil), (*options.Ungrouped)...)
	}
	if options.Grouped == nil {
		return nil
	}
	out := make([]acpsdk.SessionConfigSelectOption, 0)
	for _, group := range *options.Grouped {
		out = append(out, group.Options...)
	}
	return out
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func stringPtrValue(value *string) string {
	if value == nil {
		return ""
	}
	return strings.TrimSpace(*value)
}
