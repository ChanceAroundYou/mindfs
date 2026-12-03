package main

import "flag"

// workflowParallelBranchesFlag 是「同一轮 Run 内只读 Agent 分支并发」的节点本地开关。
// 默认关闭；config.json 的 workflow.parallel_branches 可显式打开，显式 flag 胜出。
// 定义放在兄弟文件而不是 main() 里，装配函数才能维持在 500 行硬线内。
var workflowParallelBranchesFlag = flag.Bool("workflow-parallel-branches", false, "run ready read-only agent branches of one workflow run in parallel")
