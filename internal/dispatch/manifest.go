package dispatch

import (
	"fmt"
	"sort"
	"strings"
)

// ManifestEntry is one explicitly allowed model. Agent is only used by the
// MindFS adapter, which must know which agent serves the model.
type ManifestEntry struct {
	ID               string
	Agent            string
	AllowLongContext bool
}

// Manifest is the explicit model allowlist for a harness. A model must be
// listed here (after alias canonicalization) before any probe runs.
type Manifest struct {
	Harness                string
	Entries                map[string]ManifestEntry
	AllowLongContextSuffix bool
}

func newManifest(harness string, allowLongContext bool, entries map[string]ManifestEntry) Manifest {
	return Manifest{Harness: harness, Entries: entries, AllowLongContextSuffix: allowLongContext}
}

func (m Manifest) sortedIDs() []string {
	ids := make([]string, 0, len(m.Entries))
	for id := range m.Entries {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// Validate canonicalizes the input and enforces the explicit allowlist.
// Empty, wildcard, implicit-default and unknown models are rejected before
// any child process or HTTP probe is made.
func (m Manifest) Validate(model string) (string, ManifestEntry, error) {
	raw := strings.TrimSpace(model)
	if raw == "" {
		return "", ManifestEntry{}, newError(ExitUnsupportedModel, "unsupported_model", "empty model is not allowed; pass an explicit model from the %s manifest", m.Harness)
	}
	if strings.ContainsAny(raw, "*?") {
		return "", ManifestEntry{}, newError(ExitUnsupportedModel, "unsupported_model", "wildcard model %q is not allowed", raw)
	}
	base, longContext := splitLongContext(raw)
	if isImplicitModel(base) {
		return "", ManifestEntry{}, newError(ExitUnsupportedModel, "unsupported_model", "implicit/default model %q is not allowed; pass an explicit model from the %s manifest", raw, m.Harness)
	}
	canonicalBase := CanonicalAlias(base)
	entry, ok := m.Entries[canonicalBase]
	if !ok {
		return "", ManifestEntry{}, newError(ExitUnsupportedModel, "unsupported_model", "model %q is not in the %s manifest (allowed: %s)", raw, m.Harness, strings.Join(m.sortedIDs(), ", "))
	}
	if longContext {
		if !m.AllowLongContextSuffix || !entry.AllowLongContext {
			return "", ManifestEntry{}, newError(ExitUnsupportedModel, "unsupported_model", "model %q uses the long-context suffix, which is not enabled for this entry", raw)
		}
		canonicalBase += "[1m]"
	}
	return canonicalBase, entry, nil
}

func splitLongContext(model string) (string, bool) {
	if strings.HasSuffix(strings.ToLower(model), "[1m]") {
		return model[:len(model)-4], true
	}
	return model, false
}

func isImplicitModel(model string) bool {
	switch strings.ToLower(strings.TrimSpace(model)) {
	case "", "default", "auto", "inherit":
		return true
	}
	return false
}

// CanonicalAlias maps the historical short aliases to the full family names.
// The mapping mirrors the fork's model-name normalization (G-XC): short names
// stay input-compatible but never reach the harness or a receipt. Any other
// selector is returned trimmed but otherwise unchanged.
//
// This is the only alias table: the dispatch manifests and the session-side
// normalization both call it, so the allowlist and the runtime lookup cannot
// disagree about which names denote the same model.
func CanonicalAlias(base string) string {
	trimmed := strings.TrimSpace(base)
	switch strings.ToLower(trimmed) {
	case "fable", "of":
		return "fable"
	case "opus", "op":
		return "opus"
	case "sonnet", "os":
		return "sonnet"
	case "haiku", "ok":
		return "haiku"
	default:
		return trimmed
	}
}

// IsModelAlias reports whether name is a Claude family selector: either a full
// family name or one of the of/op/os/ok short aliases. "default" is excluded on
// purpose; callers that accept it as a pass-through handle it themselves.
func IsModelAlias(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "fable", "of", "opus", "op", "sonnet", "os", "haiku", "ok":
		return true
	default:
		return false
	}
}

// Claude aliases plus the current full model IDs. The Claude CLI exposes no
// model catalog command (verified against claude --help), so this explicit
// manifest is the allowlist; the dispatch self-report is the live check.
// Every entry names the agent so the turn engine can select it without a
// second harness-to-agent table.
var claudeManifest = newManifest("claude", true, map[string]ManifestEntry{
	"fable":                     {ID: "fable", Agent: "claude", AllowLongContext: true},
	"opus":                      {ID: "opus", Agent: "claude", AllowLongContext: true},
	"sonnet":                    {ID: "sonnet", Agent: "claude", AllowLongContext: true},
	"haiku":                     {ID: "haiku", Agent: "claude", AllowLongContext: true},
	"claude-fable-5-1":          {ID: "claude-fable-5-1", Agent: "claude"},
	"claude-opus-5-5":           {ID: "claude-opus-5-5", Agent: "claude"},
	"claude-sonnet-5":           {ID: "claude-sonnet-5", Agent: "claude"},
	"claude-haiku-4-5":          {ID: "claude-haiku-4-5", Agent: "claude"},
	"claude-haiku-4-5-20251001": {ID: "claude-haiku-4-5-20251001", Agent: "claude"},
})

// Codex model slugs currently listed by `codex debug models` on the supported
// CLI version. `codex debug models` is the live catalog probe; a model in this
// manifest that is absent from the live catalog is rejected as unavailable.
var codexManifest = newManifest("codex", false, map[string]ManifestEntry{
	"gpt-6.2-sol":   {ID: "gpt-6.2-sol", Agent: "codex"},
	"gpt-6.2-astra": {ID: "gpt-6.2-astra", Agent: "codex"},
	"gpt-6.3-astra": {ID: "gpt-6.3-astra", Agent: "codex"},
	"gpt-6-astra":   {ID: "gpt-6-astra", Agent: "codex"},
	"gpt-6.1-sol":   {ID: "gpt-6.1-sol", Agent: "codex"},
	"gpt-6.1-terra": {ID: "gpt-6.1-terra", Agent: "codex"},
	"gpt-6-sol":     {ID: "gpt-6-sol", Agent: "codex"},
	"gpt-6-luna":    {ID: "gpt-6-luna", Agent: "codex"},
	"gpt-5.6-sol":   {ID: "gpt-5.6-sol", Agent: "codex"},
	"gpt-5.6-terra": {ID: "gpt-5.6-terra", Agent: "codex"},
	"gpt-5.6-luna":  {ID: "gpt-5.6-luna", Agent: "codex"},
	"gpt-5.5":       {ID: "gpt-5.5", Agent: "codex"},
})

// ModelsMatch compares the requested model with the child's self-report.
// Exact matches always pass. For Claude-backed runs, a family match
// (sonnet ↔ claude-sonnet-5) is accepted because the provider reports a
// canonical full ID; a different family still fails. Other agents require an
// exact match. The allowlist is keyed by agent, not by harness.
func ModelsMatch(agent, requested, reported string) (bool, string) {
	req := strings.TrimSpace(requested)
	rep := strings.TrimSpace(reported)
	if rep == "" {
		return false, "no_child_model_report"
	}
	if req == rep {
		return true, "exact"
	}
	agent = strings.TrimSpace(agent)
	if agent == "" {
		return true, ""
	}
	claudeBacked := agent == "claude"
	if claudeBacked {
		if rf, pf := claudeFamily(req), claudeFamily(rep); rf != "" && rf == pf {
			return true, "family_match"
		}
	}
	return false, "different_model"
}

func claudeFamily(model string) string {
	s := strings.ToLower(strings.TrimSpace(model))
	s = strings.TrimSuffix(s, "[1m]")
	s = strings.TrimPrefix(s, "anthropic.")
	s = strings.TrimPrefix(s, "claude-")
	for _, family := range []string{"fable", "opus", "sonnet", "haiku"} {
		if strings.HasPrefix(s, family) {
			return family
		}
	}
	return s
}

// agentManifests is the single source of truth for which agents carry a model
// list. manifestFor, ManifestAgents and the adapter registry all read it, so a
// new agent cannot be dispatchable while staying invisible to validation.
var agentManifests = map[string]Manifest{"claude": claudeManifest, "codex": codexManifest}

// manifestFor keys manifests by agent. An agent without a manifest carries no
// allowlist, so the caller skips validation instead of inventing a list.
func manifestFor(agent string) (Manifest, bool) {
	m, ok := agentManifests[strings.ToLower(strings.TrimSpace(agent))]
	return m, ok
}

// ValidateModel enforces the explicit-model contract against a harness manifest.
// It canonicalizes the model and rejects empty, implicit, wildcard and unknown
// models. Exported so non-dispatch callers (the workflow engine) can require the
// same allowlist instead of silently falling back to a harness default. Unknown
// harnesses carry no allowlist, so they fail closed.
func ValidateModel(harness, model string) (string, error) {
	m, ok := manifestFor(strings.ToLower(strings.TrimSpace(harness)))
	if !ok {
		return "", fmt.Errorf("unknown harness %q: no model allowlist", harness)
	}
	canonical, _, err := m.Validate(model)
	if err != nil {
		return "", err
	}
	return canonical, nil
}

// ResolveHarnessModel maps a canonical model selector to the manifest entry of
// its harness, including the agent a turn engine must launch. Unknown harness
// or model fails closed.
func ResolveHarnessModel(harness, model string) (ManifestEntry, bool) {
	m, ok := manifestFor(strings.ToLower(strings.TrimSpace(harness)))
	if !ok {
		return ManifestEntry{}, false
	}
	base, _ := splitLongContext(strings.TrimSpace(model))
	entry, ok := m.Entries[CanonicalAlias(base)]
	return entry, ok
}

func (m Manifest) String() string {
	return fmt.Sprintf("%s manifest (%d models)", m.Harness, len(m.Entries))
}

// ManifestAgents names the agents that carry a manifest. It is the single list
// the adapter registry and the enum source both read, so an agent cannot be
// dispatchable while staying invisible to validation.
func ManifestAgents() []string {
	names := make([]string, 0, len(agentManifests))
	for name := range agentManifests {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// ResolveAgent resolves agent=auto: it names the agent whose manifest serves the
// model. An empty, implicit or unknown model resolves to nothing — the caller
// must fail closed instead of falling back to a default agent.
func ResolveAgent(model string) (string, bool) {
	canonical := CanonicalAlias(model)
	if canonical == "" || isImplicitModel(canonical) {
		return "", false
	}
	for _, agent := range ManifestAgents() {
		entry, ok := ResolveHarnessModel(agent, model)
		if ok && strings.TrimSpace(entry.Agent) != "" {
			return entry.Agent, true
		}
	}
	return "", false
}

// AllowedModels 返回某个 harness 的 manifest 里的模型 id，按 id 排序。
// 没有这个 harness 的 manifest 时返回 nil, false —— 调用方据此决定「不校验」，
// 而不是另编一份名单出来。
func AllowedModels(harness string) ([]string, bool) {
	m, ok := manifestFor(harness)
	if !ok {
		return nil, false
	}
	ids := m.sortedIDs()
	if len(ids) == 0 {
		return nil, false
	}
	return ids, true
}
