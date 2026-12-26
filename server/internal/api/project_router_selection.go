package api

import (
	"slices"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/agent/types"
	"mindfs/server/internal/kanban"
)

// Send only the model catalogue. Provider settings, login and service
// controls belong to ordinary sessions, not to a project selection.
type projectAgentOption struct {
	DefaultModelID string            `json:"default_model_id,omitempty"`
	Name           string            `json:"name"`
	Models         []types.ModelInfo `json:"models"`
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
