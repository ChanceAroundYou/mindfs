package kanban

import (
	"strings"

	"mindfs/server/internal/agent/claude"
)

// normalizeTaskModel 把任务侧写入的 Claude 家族短名（of/op/os/ok）归一成全名。
// 路由器的 set_node_model 与工作流节点参数是用户/模型可写的入口，短名一旦落进
// 节点参数就会在后续 node_runs / router_events 里持续出现。
func normalizeTaskModel(model string) string {
	return claude.CanonicalModel(strings.TrimSpace(model))
}
