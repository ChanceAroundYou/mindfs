package preferences

import (
	"path/filepath"
	"testing"

	"mindfs/server/internal/agent"
	agenttypes "mindfs/server/internal/agent/types"
)

func TestSessionNamingDefaultsPersistAndReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), preferencesFileName)
	store := &Store{
		path: path,
		data: UserPreferences{Agents: map[string]AgentDefaults{}},
	}
	if err := store.UpdateSessionNamingDefaults(" codex ", " gpt-5.4 ", true); err != nil {
		t.Fatalf("UpdateSessionNamingDefaults: %v", err)
	}
	if got := store.SessionNamingDefaults(); got != (SessionNamingDefaults{Agent: "codex", Model: "gpt-5.4", Disabled: true}) {
		t.Fatalf("SessionNamingDefaults = %#v", got)
	}

	reloaded := &Store{
		path: path,
		data: UserPreferences{Agents: map[string]AgentDefaults{}},
	}
	if err := reloaded.load(); err != nil {
		t.Fatalf("load: %v", err)
	}
	if got := reloaded.SessionNamingDefaults(); got != (SessionNamingDefaults{Agent: "codex", Model: "gpt-5.4", Disabled: true}) {
		t.Fatalf("reloaded SessionNamingDefaults = %#v", got)
	}
}

func TestSessionNamingDefaultsAllowDefaultModel(t *testing.T) {
	store := &Store{
		path: filepath.Join(t.TempDir(), preferencesFileName),
		data: UserPreferences{Agents: map[string]AgentDefaults{}},
	}
	if err := store.UpdateSessionNamingDefaults("codex", "", false); err != nil {
		t.Fatalf("UpdateSessionNamingDefaults with default model: %v", err)
	}
	if got := store.SessionNamingDefaults(); got != (SessionNamingDefaults{Agent: "codex"}) {
		t.Fatalf("SessionNamingDefaults = %#v", got)
	}
	if err := store.UpdateSessionNamingDefaults("", "gpt-5.4", false); err == nil {
		t.Fatal("UpdateSessionNamingDefaults without agent succeeded")
	}
	if err := store.UpdateSessionNamingDefaults("", "", true); err != nil {
		t.Fatalf("UpdateSessionNamingDefaults disabled without agent: %v", err)
	}
	if got := store.SessionNamingDefaults(); got != (SessionNamingDefaults{Disabled: true}) {
		t.Fatalf("disabled SessionNamingDefaults = %#v", got)
	}
}

func TestIdleSessionResourceReleaseHoursDefaultAndPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), preferencesFileName)
	store := &Store{path: path, data: UserPreferences{Agents: map[string]AgentDefaults{}}}
	if got := store.IdleSessionResourceReleaseHours(); got != 72 {
		t.Fatalf("default hours = %d, want 72", got)
	}
	if err := store.UpdateIdleSessionResourceReleaseHours(24); err != nil {
		t.Fatalf("UpdateIdleSessionResourceReleaseHours: %v", err)
	}
	reloaded := &Store{path: path, data: UserPreferences{Agents: map[string]AgentDefaults{}}}
	if err := reloaded.load(); err != nil {
		t.Fatalf("load: %v", err)
	}
	if got := reloaded.IdleSessionResourceReleaseHours(); got != 24 {
		t.Fatalf("reloaded hours = %d, want 24", got)
	}
	if err := store.UpdateIdleSessionResourceReleaseHours(0); err == nil {
		t.Fatal("zero hours unexpectedly accepted")
	}
}

func TestNewProjectMetaLocationDefaultAndPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), preferencesFileName)
	store := &Store{path: path, data: UserPreferences{Agents: map[string]AgentDefaults{}}}
	if got := store.NewProjectMetaLocation(); got != "project" {
		t.Fatalf("default location = %q", got)
	}
	if err := store.UpdateNewProjectMetaLocation("home"); err != nil {
		t.Fatal(err)
	}
	reloaded := &Store{path: path, data: UserPreferences{Agents: map[string]AgentDefaults{}}}
	if err := reloaded.load(); err != nil {
		t.Fatal(err)
	}
	if got := reloaded.NewProjectMetaLocation(); got != "home" {
		t.Fatalf("reloaded location = %q", got)
	}
	if err := store.UpdateNewProjectMetaLocation("other"); err == nil {
		t.Fatal("invalid location unexpectedly accepted")
	}
}

func TestApplyAgentDefaultsModelSource(t *testing.T) {
	models := []agenttypes.ModelInfo{
		{ID: "default"},
		{ID: "sonnet"},
		{ID: "haiku"},
	}
	statuses := []agent.Status{{Name: "claude", DefaultModelID: "sonnet", Models: models}}

	// 用户显式选择过的模型覆盖 provider 默认，并标记来源。
	store := &Store{
		path: filepath.Join(t.TempDir(), preferencesFileName),
		data: UserPreferences{Agents: map[string]AgentDefaults{
			"claude": {Model: "haiku", ModelSource: AgentDefaultSourceUser},
		}},
	}
	out := store.ApplyAgentDefaults(statuses)
	if out[0].DefaultModelID != "haiku" || out[0].DefaultModelSource != AgentDefaultSourceUser {
		t.Fatalf("user default = %q/%q, want haiku/user", out[0].DefaultModelID, out[0].DefaultModelSource)
	}

	// 历史版本写入的 Model 没有来源标记，必须忽略，保留 provider 默认。
	legacyStore := &Store{
		path: filepath.Join(t.TempDir(), preferencesFileName),
		data: UserPreferences{Agents: map[string]AgentDefaults{
			"claude": {Model: "haiku"},
		}},
	}
	out = legacyStore.ApplyAgentDefaults(statuses)
	if out[0].DefaultModelID != "sonnet" || out[0].DefaultModelSource != AgentDefaultSourceConfig {
		t.Fatalf("legacy default = %q/%q, want sonnet/config", out[0].DefaultModelID, out[0].DefaultModelSource)
	}

	// 显式设置但模型已不在当前目录（provider 切换后），回退到目录第一个可选模型。
	staleStore := &Store{
		path: filepath.Join(t.TempDir(), preferencesFileName),
		data: UserPreferences{Agents: map[string]AgentDefaults{
			"claude": {Model: "of", ModelSource: AgentDefaultSourceUser},
		}},
	}
	out = staleStore.ApplyAgentDefaults(statuses)
	if out[0].DefaultModelID != "sonnet" {
		t.Fatalf("stale default = %q, want sonnet", out[0].DefaultModelID)
	}
}

func TestSetAgentDefaultModelPersistAndClear(t *testing.T) {
	path := filepath.Join(t.TempDir(), preferencesFileName)
	store := &Store{path: path, data: UserPreferences{Agents: map[string]AgentDefaults{}}}
	if err := store.SetAgentDefaultModel(" claude ", " haiku "); err != nil {
		t.Fatalf("SetAgentDefaultModel: %v", err)
	}

	reloaded := &Store{path: path, data: UserPreferences{Agents: map[string]AgentDefaults{}}}
	if err := reloaded.load(); err != nil {
		t.Fatalf("load: %v", err)
	}
	got := reloaded.data.Agents["claude"]
	if got.Model != "haiku" || got.ModelSource != AgentDefaultSourceUser {
		t.Fatalf("persisted = %#v, want haiku/user", got)
	}

	// 空值清除显式选择，来源随之清空。
	if err := reloaded.SetAgentDefaultModel("claude", ""); err != nil {
		t.Fatalf("clear: %v", err)
	}
	got = reloaded.data.Agents["claude"]
	if got.Model != "" || got.ModelSource != "" {
		t.Fatalf("cleared = %#v, want empty", got)
	}
}

func TestAgentCustomModelsPersistAndMergeIntoCatalog(t *testing.T) {
	path := filepath.Join(t.TempDir(), preferencesFileName)
	store := &Store{
		path: path,
		data: UserPreferences{Agents: map[string]AgentDefaults{}},
	}
	if err := store.UpdateAgentCustomModels(" codex ", []string{" of ", "", "of", "gpt-6-luna"}); err != nil {
		t.Fatalf("UpdateAgentCustomModels: %v", err)
	}
	if got := store.AgentCustomModels("codex"); len(got) != 2 || got[0] != "of" || got[1] != "gpt-6-luna" {
		t.Fatalf("custom models = %#v", got)
	}

	reloaded := &Store{path: path, data: UserPreferences{Agents: map[string]AgentDefaults{}}}
	if err := reloaded.load(); err != nil {
		t.Fatalf("load: %v", err)
	}
	if got := reloaded.AgentCustomModels("codex"); len(got) != 2 || got[0] != "of" {
		t.Fatalf("reloaded custom models = %#v", got)
	}

	statuses := []agent.Status{{
		Name:           "codex",
		DefaultModelID: "of",
		Models:         []agenttypes.ModelInfo{{ID: "gpt-6-luna", Name: "Luna"}},
	}}
	out := reloaded.ApplyAgentDefaults(statuses)
	// gpt-6-luna 既在厂商目录也在自定义列表里，只保留一份；新增的是 of。
	if len(out[0].Models) != 2 || out[0].Models[1].ID != "of" {
		t.Fatalf("models = %#v, want built-in + custom of", out[0].Models)
	}
	// 自定义模型必须能在默认模型校验里活下来，否则刚添加就被回退。
	if out[0].DefaultModelID != "of" {
		t.Fatalf("default model = %q, want of", out[0].DefaultModelID)
	}

	if err := reloaded.UpdateAgentCustomModels("codex", nil); err != nil {
		t.Fatalf("clear custom models: %v", err)
	}
	if got := reloaded.AgentCustomModels("codex"); len(got) != 0 {
		t.Fatalf("custom models after clear = %#v", got)
	}
}
