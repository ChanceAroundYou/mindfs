package main

import (
	"fmt"
	"strings"

	"mindfs/internal/dispatch"
	"mindfs/server/app"
)

// A shared explicit selection remains authoritative until the profile opts
// into a separate Task Router. Model-less profiles get the fleet default.
func taskRouterSelection(cfg *startupRouterConfig, explicit map[string]bool) (app.RouterSelection, error) {
	var empty app.RouterSelection
	if explicit["router-agent"] || explicit["router-model"] {
		return empty, nil
	}
	task := app.RouterSelection{Agent: "codex", Model: "gpt-6.1-terra", Effort: "low"}
	if cfg != nil {
		if cfg.Task != nil {
			task = *cfg.Task
		} else if (cfg.Agent != nil && strings.TrimSpace(*cfg.Agent) != "") || (cfg.Model != nil && strings.TrimSpace(*cfg.Model) != "") {
			return empty, nil
		} else if cfg.Effort != nil {
			task.Effort = *cfg.Effort
		}
	}
	task.Agent = strings.TrimSpace(task.Agent)
	task.Model = strings.TrimSpace(task.Model)
	task.Effort = strings.TrimSpace(task.Effort)
	if (task.Agent != "codex" && task.Agent != "claude") || task.Model == "" || task.Model == "default" {
		return empty, fmt.Errorf("router.task requires claude or codex and an explicit model")
	}
	name, err := dispatch.ValidateModel(task.Agent, task.Model)
	if err != nil {
		return empty, fmt.Errorf("router.task.model: %w", err)
	}
	task.Model = name
	if explicit["router-effort"] {
		task.Effort = ""
		return task, nil
	}
	switch task.Effort {
	case "":
		task.Effort = "low"
	case "low", "medium", "high", "xhigh", "max":
	default:
		return empty, fmt.Errorf("invalid router.task.effort")
	}
	return task, nil
}
