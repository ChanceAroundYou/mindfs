package main

import "flag"

// workflowParallelBranchesFlag 是「同一轮 Run 内只读 Agent 分支并发」的节点本地开关。
// 默认开启（2026-12-14 自由度改造：只读并发是安全默认）；config.json 的
// workflow.parallel_branches 可显式关闭，显式 flag 胜出。
// 定义放在兄弟文件而不是 main() 里，装配函数才能维持在 500 行硬线内。
var workflowParallelBranchesFlag = flag.Bool("workflow-parallel-branches", true, "run ready read-only agent branches of one workflow run in parallel")

// workflowParallelBranchLimitFlag 是只读分支并发开启时一批最多推进的节点数。
// 默认 4；0 表示不额外限流。config.json 的 workflow.parallel_branch_limit 可覆盖，
// 显式 flag 胜出。
var workflowParallelBranchLimitFlag = flag.Int("workflow-parallel-branch-limit", 4, "max read-only agent branches run concurrently when workflow parallel branches is enabled (0 = no extra cap)")
