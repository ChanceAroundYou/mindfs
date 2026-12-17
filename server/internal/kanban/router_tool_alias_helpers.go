package kanban

func routerToolLookup(tools []RouterToolSpec) map[string]RouterToolSpec {
	lookup := make(map[string]RouterToolSpec, len(tools))
	for _, tool := range tools {
		lookup[tool.Name] = tool
	}
	return lookup
}
