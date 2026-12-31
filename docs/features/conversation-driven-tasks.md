# 对话式任务

MindFS Task 表达一项工作目标并保留要求、执行者、进展、问题、历史和成果。普通任务默认由一个 Worker 直接执行；Project Router 负责项目目标内的持续推进、查证、分工、纠偏和交付。Run、Node 和 Workflow 细节由执行层记录，普通用户不必手工管理。

## 创建普通任务

在看板或任务入口提交名称和目标。CLI 示例：

```sh
mindfs task create "查明同步失败原因并修复可复现的问题" --name "修复同步失败"
```

CLI 可用的 Agent、模型、思考档、延迟执行、工作树与 Workflow 选择参数以 `mindfs task --help` 为准。普通建卡默认单 Worker 直接启动；用户明确选择的 Agent、Workflow 或延迟启动不能被 Router 改写。需要 Project Router 规划时，明确使用项目任务入口，不把该流程加到每张普通卡前面。

建卡受理、Worker 启动、结果交付是不同事实。出现执行错误或未知结果时先查看原卡和执行回执，不用重复建卡猜测结果。

## 继续与返修

在原任务详情留言，补充要求、回答问题、请求补证或描述返修。Project Router 核对原始目标、当前成果、执行历史和限制，优先复用原卡及合适 Session；需要隔离写入或并行工作时再使用独立工作树或拆分任务。普通任务无需用户指定 Run 或 Node。

未写清楚时，Router 会先查证和解释阻塞。补材料不等于真实缺陷，工具故障不等于产品问题。返修完成后按原要求和当前交付版本重新验证。交付验收、任务完成和归档分别记录。

## 查看状态与历史

任务状态为 `pending`、`running`、`success` 或 `cancelled`。任务详情和 `mindfs task runs <id>` 展示当前客户端提供的留言与执行记录。完整历史的跨来源聚合、分页下钻和压缩后原文恢复属于[生命周期计划 P1 目标](../plans/2026-12-23-task-lifecycle.md#p0–p5-目标路线与退出条件)，不能从本机 CLI 帮助推断为所有运行版本都已提供。状态摘要不取代原始要求、回执或交付证据。

```sh
mindfs task get <id|#N>
mindfs task runs <id>
mindfs task message <id> "请补上原结果的测试证据"
mindfs task list --archived exclude
```

只有终态任务可归档。取消归档不会恢复执行，也不改变终态。详细任务模型、当前/目标边界与验收路线见[Project Router 与普通任务生命周期](../project-router.md)和[实施计划](../plans/2026-12-23-task-lifecycle.md)。
