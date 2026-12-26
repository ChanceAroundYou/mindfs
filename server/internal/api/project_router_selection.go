package api

import (
	"slices"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/agent/types"
)

// Send only the model catalogue. Provider settings, login and service
// controls belong to ordinary sessions, not to a project selection.
type projectAgentOption struct {
	Name   string            `json:"name"`
	Models []types.ModelInfo `json:"models"`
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
				for _, model := range status.Models {
					if !model.Hidden && model.ID != "" {
						item.Models = append(item.Models, types.ModelInfo{ID: model.ID, Name: model.Name})
					}
				}
			}
		}
		options = append(options, item)
	}
	return options
}

func validProjectSelection(options []projectAgentOption, name, model string) bool {
	return slices.ContainsFunc(options, func(opt projectAgentOption) bool {
		return opt.Name == name && (model == "" || slices.ContainsFunc(opt.Models, func(m types.ModelInfo) bool { return m.ID == model }))
	})
}
