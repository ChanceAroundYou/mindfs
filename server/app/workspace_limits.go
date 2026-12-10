package app

// parallelBranchLimitValue 返回只读分支并发上限。未注入时返回 ok=false，调用方
// 跳过设置，让 kanban 沿用自身默认值；已注入时 0 表示不额外限流。
func (s sharedServices) parallelBranchLimitValue() (int, bool) {
	if s.parallelBranchLimit == nil {
		return 0, false
	}
	return *s.parallelBranchLimit, true
}
