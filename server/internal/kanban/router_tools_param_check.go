package kanban

import "fmt"

// checkNodeParamEnums 在工具层挡掉坏值：Router 本轮就能改对，而不是把
// 「model 拼错一个字母」拖到执行期才炸。没有枚举来源时不拦。
func (e *routerToolEnv) checkNodeParamEnums(graph *WorkflowDefinition) error {
	if graph == nil {
		return nil
	}
	return nodeParamEnumError(ValidateWorkflowNodeParams(*graph, nodeParamEnumsProvider()))
}

// checkPatchNodeParamEnums 只校验 patch 带进来的节点：整张图不是这次改的。
func (e *routerToolEnv) checkPatchNodeParamEnums(operations []WorkflowPatchOperation) error {
	nodes := make([]WorkflowNode, 0, len(operations))
	for _, op := range operations {
		if op.Node != nil {
			nodes = append(nodes, *op.Node)
		}
	}
	if len(nodes) == 0 {
		return nil
	}
	return nodeParamEnumError(ValidateWorkflowNodeParams(WorkflowDefinition{Nodes: nodes}, nodeParamEnumsProvider()))
}

func nodeParamEnumError(problems []NodeParamProblem) error {
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("节点参数不合法：%s", nodeParamProblemsText(problems))
}
