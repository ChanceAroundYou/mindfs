package api

import (
	"slices"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/agent/types"
	"mindfs/server/internal/kanban"
)

// Only expose model and turn controls. Login and provider settings stay private.
type projectAgentOption struct {
	SupportsFastService bool              `json:"supports_fast_service,omitempty"`
	DefaultFastService  string            `json:"default_fast_service,omitempty"`
	DefaultModelID      string            `json:"default_model_id,omitempty"`
	Name                string            `json:"name"`
	Models              []types.ModelInfo `json:"models"`
}

func (s *AppContext) projectAgentOptions() []projectAgentOption {
	var options []projectAgentOption
	var statuses []agent.Status
	if p := s.GetProber(); p != nil {
		statuses = p.GetConfiguredStatuses()
		if prefs := s.GetPreferences(); prefs != nil {
			statuses = prefs.ApplyAgentDefaults(statuses)
		}
	}
	for _, name := range []string{"claude", "codex"} {
		if name == "claude" && CheckProjectClaudeAdapter(s.Agents, name) != nil ||
			name == "codex" && CheckProjectCodexAdapter(s.Agents, name) != nil {
			continue
		}
		item := projectAgentOption{Name: name}
		for _, status := range statuses {
			if status.Name == name {
				item = projectModelCatalog(status)
			}
		}
		options = append(options, item)
	}
	return options
}

// Only expose visible model capabilities, never provider or login metadata.
// Resolve the default in the same order as applyMessageRuntimeDefaultsFromStatus.
func projectModelCatalog(status agent.Status) projectAgentOption {
	item := projectAgentOption{Name: status.Name}
	if status.Name == "codex" && status.SupportsFastService {
		item.SupportsFastService = true
		item.DefaultFastService = status.DefaultFastService
	}
	selected := status.DefaultModelID
	if selected == "" {
		selected = status.CurrentModelID
	}
	for _, m := range status.Models {
		if m.Hidden || m.ID == "" {
			continue
		}
		if m.ID == selected {
			item.DefaultModelID = m.ID
		}
		model := types.ModelInfo{ID: m.ID, Name: m.Name}
		if m.SupportEffort {
			model.Efforts = m.Efforts
			if len(model.Efforts) == 0 {
				model.Efforts = status.Efforts
			}
			model.SupportEffort = len(model.Efforts) > 0
		}
		item.Models = append(item.Models, model)
	}
	return item
}

func validProjectSelection(options []projectAgentOption, name, model string, effort *string) bool {
	return slices.ContainsFunc(options, func(opt projectAgentOption) bool {
		if opt.Name != name {
			return false
		}
		target := model
		if target == "" {
			if effort == nil || *effort == "" {
				return true
			}
			target = opt.DefaultModelID
		}
		return slices.ContainsFunc(opt.Models, func(m types.ModelInfo) bool {
			return m.ID == target && (effort == nil || *effort == "" || m.SupportEffort && slices.Contains(m.Efforts, *effort))
		})
	})
}

func (s *AppContext) ProjectReviewerAvailable(v kanban.RouterSelection) bool {
	return v.Agent == "codex" && v.Model != "" && validProjectSelection(s.projectAgentOptions(), v.Agent, v.Model, &v.Effort)
}

func validProjectFastService(options []projectAgentOption, name string, fast *string) bool {
	return fast == nil || name == "codex" && slices.Contains(agent.FastServiceValues, *fast) &&
		slices.ContainsFunc(options, func(opt projectAgentOption) bool {
			return opt.Name == name && opt.SupportsFastService
		})
}

// Resolve an unset choice before opening the runtime. Explicit models skip
// ordinary default resolution, and a previous turn may have used another tier.
func (s *AppContext) projectFastService(override string) string {
	if override != "" {
		return override
	}
	if p := s.GetProber(); p != nil {
		if status, ok := p.GetStatus("codex"); ok && status.SupportsFastService {
			if prefs := s.GetPreferences(); prefs != nil {
				status = prefs.ApplyAgentDefaults([]agent.Status{status})[0]
			}
			if status.DefaultFastService == "on" {
				return "on"
			}
		}
	}
	return "off"
}
