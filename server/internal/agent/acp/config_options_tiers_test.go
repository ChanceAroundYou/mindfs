package acp

import (
	"reflect"
	"testing"

	types "mindfs/server/internal/agent/types"

	acpsdk "github.com/coder/acp-go-sdk"
)

func makeSelectOption(category acpsdk.SessionConfigOptionCategory, id, current string, values ...string) acpsdk.SessionConfigOption {
	items := make(acpsdk.SessionConfigSelectOptionsUngrouped, 0, len(values))
	for _, value := range values {
		items = append(items, acpsdk.SessionConfigSelectOption{
			Value: acpsdk.SessionConfigValueId(value),
			Name:  value,
		})
	}
	return acpsdk.SessionConfigOption{Select: &acpsdk.SessionConfigOptionSelect{
		Category:     &category,
		Id:           acpsdk.SessionConfigId(id),
		Name:         id,
		CurrentValue: acpsdk.SessionConfigValueId(current),
		Options:      acpsdk.SessionConfigSelectOptions{Ungrouped: &items},
		Type:         "select",
	}}
}

func modelState(ids ...string) *acpsdk.SessionModelState {
	models := make([]acpsdk.ModelInfo, 0, len(ids))
	for _, id := range ids {
		models = append(models, acpsdk.ModelInfo{ModelId: acpsdk.ModelId(id), Name: id})
	}
	return &acpsdk.SessionModelState{AvailableModels: models}
}

// agy 的模型变体把档位编进 id（claude-opus-5-5-high）；模型选择项只有基名。
// ListModels 必须把档位归纳回各自的基模型，否则 opus 会被列出它不支持的 xhigh/max。
func TestMapModelConfigOptionsDerivesPerModelEfforts(t *testing.T) {
	options := []acpsdk.SessionConfigOption{
		makeSelectOption(acpsdk.SessionConfigOptionCategoryModel, "model", "gemini-4-neon",
			"gemini-4-neon", "gemini-4-carbon", "gemini-pro-orchestrator-neon", "claude-opus-5-5"),
		makeSelectOption(acpsdk.SessionConfigOptionCategoryThoughtLevel, "thought_level", "high",
			"low", "medium", "high", "xhigh"),
	}
	state := modelState(
		"gemini-4-neon-high", "gemini-4-neon-xhigh", "gemini-4-neon-medium", "gemini-4-neon-low",
		"gemini-4-carbon-medium", "gemini-4-carbon-high", "gemini-4-carbon-low",
		"claude-opus-5-5-low", "claude-opus-5-5-medium", "claude-opus-5-5-high",
		"gemini-pro-orchestrator-neon",
	)

	list := mapModelConfigOptions(options, modelTierEfforts(state))
	if list.CurrentModelID != "gemini-4-neon" {
		t.Fatalf("CurrentModelID = %q", list.CurrentModelID)
	}
	byID := map[string]types.ModelInfo{}
	for _, model := range list.Models {
		byID[model.ID] = model
	}

	cases := []struct {
		id          string
		wantEfforts []string
		wantSupport bool
	}{
		{"gemini-4-neon", []string{"low", "medium", "high", "xhigh"}, true},
		{"gemini-4-carbon", []string{"low", "medium", "high"}, true},
		{"claude-opus-5-5", []string{"low", "medium", "high"}, true},
		// 没有任何 tier 变体 = 该模型不支持档位，不能回退成会话级全量档位。
		{"gemini-pro-orchestrator-neon", nil, false},
	}
	for _, tc := range cases {
		got, ok := byID[tc.id]
		if !ok {
			t.Fatalf("missing model %q", tc.id)
		}
		if !reflect.DeepEqual(got.Efforts, tc.wantEfforts) {
			t.Errorf("%s Efforts = %v, want %v", tc.id, got.Efforts, tc.wantEfforts)
		}
		if got.SupportEffort != tc.wantSupport {
			t.Errorf("%s SupportEffort = %v, want %v", tc.id, got.SupportEffort, tc.wantSupport)
		}
	}
}

func TestMapModelConfigOptionsWithoutTierVariantsKeepsSessionSupport(t *testing.T) {
	// 没有 tier 变体（普通 ACP agent）时保持旧行为：沿用会话级 supportEffort。
	options := []acpsdk.SessionConfigOption{
		makeSelectOption(acpsdk.SessionConfigOptionCategoryModel, "model", "m1", "m1", "m2"),
		makeSelectOption(acpsdk.SessionConfigOptionCategoryThoughtLevel, "thought_level", "high", "low", "high"),
	}
	list := mapModelConfigOptions(options, nil)
	for _, model := range list.Models {
		if !model.SupportEffort {
			t.Errorf("%s SupportEffort = false, want true (session-level)", model.ID)
		}
		if model.Efforts != nil {
			t.Errorf("%s Efforts = %v, want nil", model.ID, model.Efforts)
		}
	}
}

func TestSplitThoughtLevelSuffix(t *testing.T) {
	cases := map[string][2]string{
		"claude-opus-5-5-high":         {"claude-opus-5-5", "high"},
		"gemini-4-neon-xhigh":          {"gemini-4-neon", "xhigh"},
		"gemini-pro-orchestrator":      {"gemini-pro-orchestrator", ""},
		"gemini-pro-orchestrator-neon": {"gemini-pro-orchestrator-neon", ""},
	}
	for id, want := range cases {
		base, tier := splitThoughtLevelSuffix(id)
		if base != want[0] || tier != want[1] {
			t.Errorf("splitThoughtLevelSuffix(%q) = (%q,%q), want (%q,%q)", id, base, tier, want[0], want[1])
		}
	}
}

// 请求到不受支持的档位时映射到该模型支持的最高档，而不是让 agent 以 -32602 拒绝。
func TestResolveThoughtLevelMapsDownToHighestSupported(t *testing.T) {
	opus := findSelectOrFail(t, []acpsdk.SessionConfigOption{
		makeSelectOption(acpsdk.SessionConfigOptionCategoryThoughtLevel, "thought_level", "high", "low", "medium", "high"),
	})
	neon := findSelectOrFail(t, []acpsdk.SessionConfigOption{
		makeSelectOption(acpsdk.SessionConfigOptionCategoryThoughtLevel, "thought_level", "high", "low", "medium", "high", "xhigh"),
	})

	cases := []struct {
		name      string
		option    acpsdk.SessionConfigOptionSelect
		requested string
		want      string
	}{
		{"opus max -> high", opus, "max", "high"},
		{"opus xhigh -> high", opus, "xhigh", "high"},
		{"opus supported low stays", opus, "low", "low"},
		{"neon xhigh supported stays", neon, "xhigh", "xhigh"},
		{"neon max -> xhigh", neon, "max", "xhigh"},
		{"empty requested stays empty", opus, "", ""},
	}
	for _, tc := range cases {
		if got := resolveThoughtLevel(tc.option, tc.requested); got != tc.want {
			t.Errorf("%s: resolveThoughtLevel(%q) = %q, want %q", tc.name, tc.requested, got, tc.want)
		}
	}
}

func findSelectOrFail(t *testing.T, options []acpsdk.SessionConfigOption) acpsdk.SessionConfigOptionSelect {
	t.Helper()
	option, ok := findSelectConfigOption(options, acpsdk.SessionConfigOptionCategoryThoughtLevel)
	if !ok {
		t.Fatalf("thought_level option missing")
	}
	return option
}
