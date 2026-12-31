# 对话式任务

MindFS Task 表达一项工作目标并保留要求、执行者、进展、问题、历史和成果。普通任务默认由一个 Worker 直接执行；Project Router 负责项目目标内的持续推进、查证、分工、纠偏和交付。Run、Node 和 Workflow 细节由执行层记录，普通用户不必手工管理。

## 创建普通任务

在看板或任务入口提交名称和目标。CLI 示例：

```sh
mindfs task create "查明同步失败原因并修复可复现的问题" --name "修复同步失败"
```

希望稍后再做时，建卡加 `--defer`，准备好后用 `mindfs task start` 和原任务完整 ID。需要隔离修改时加 `--worktree`。保留已选的模型、思考档和工作流。需要负责人先规划时，改用 `mindfs project create-task --root "$ROOT" "梳理依赖并安排迁移"`。本机受管普通会话的 `ROOT` 填当前项目根编号。

**跨节点建卡**需要对应操作权限。在项目建卡命令上指定 `--node "$NODE" --root "$ROOT"`，此时 `ROOT` 填远端项目根编号。可用 `--task-key "$TASK_KEY"` 固定建卡标识，重试时保留原值。本机只换 `--root` 不能向另一项目建卡。已有卡片时直接留言。

## 继续与返修

在原卡补充限制或描述具体缺口。例如“请校正报告中的数值和计时，沿用已有实验结果，不重跑”。只缺材料时说明要哪份原始记录。适合继续的会话可以复用，写入前先核对是否仍有其他执行者。

下例适用于受管普通会话。把项目、编号和完整 ID 换成自己的值。井号要用引号包住。先读原卡，再决定是否发出留言。

```sh
mindfs task list --root "$ROOT" --archived exclude
mindfs task get '#298' --root "$ROOT" --json
mindfs task runs "$TASK_ID" --root "$ROOT" --json
```

主控跨节点留言时，查询和发信使用同一节点与项目。仅在两端都支持转交时使用。以下最后一行会发出真实指令。

```sh
mindfs task get '#298' --node "$NODE" --root "$ROOT" --json
mindfs task message '#298' "只修正验证报告，不重跑实验" --node "$NODE" --root "$ROOT" --request-id "$REQUEST_ID"
```

`NODE` 指目标节点，`REQUEST_ID` 为本次指令选定的唯一请求号。也可用完整任务 ID。主控将正文交给目标项目负责人，无需寻找旧主控会话。跨项目留言不传模型或工作流选项。Worker 在同项目发出的同名命令用于汇报进展。

## 查看状态与历史

| 看到什么 | 如何判断 |
|---|---|
| 建卡成功或留言已入队 | 核对原卡的最新执行和会话。结果未知时先查原请求，避免换号重复发送 |
| 任务显示 `running` | 查看最新执行者和最近产出。任务可能在等依赖，也可能已有节点失败 |
| 执行者报告成功 | 核对当前交付版本、验证结果和未完成项。需要上线时还要核实目标设备 |

任务有 `pending`、`running`、`success`、`cancelled` 四种状态。只有终态任务可归档。取消归档恢复可见性，保留原终态。当前详情可见范围依客户端而定，跨来源完整历史属于 [P1 计划](../plans/2026-12-23-task-lifecycle.md#p0–p5-目标路线与退出条件)。详见[负责人职责与交付标准](../project-router.md)。
