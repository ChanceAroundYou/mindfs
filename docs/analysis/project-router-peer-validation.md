# Project Router peer 工具隔离验证

验证日期：2026-12-28（Asia/Shanghai）
范围：`project_peer_status`、`project_peer_create_task`、`project_peer_select`

## 方法和边界

新增测试 `TestProjectRouterPeerValidationIsolatedTwoEnds` 使用两个彼此独立的本地 kanban 服务/临时任务库作为来源端和目标端。两个项目故意使用相同的 `ProjectID`，但使用不同来源 root、目标 root 和服务实例；另在目标服务内建立第二个项目，检查选型隔离。

peer relay 是测试内的内存回调：按固定 node 与目标 root 路由，并调用目标服务的本地任务/选型 API。在线、离线和委托有效性由测试变量模拟。此验证覆盖真实工具 handler、来源 turn 检查、来源只读边界重查和目标服务副作用；不建立真实跨节点连接，不覆盖生产 relay、网络断线恢复、真实双端 SDK 调用或真实协作。

## 场景与双端证据

| 场景 | 来源端证据 | 目标端证据 | 结果判据 |
|---|---|---|---|
| 同名项目精确绑定 | turn 内请求指定 `target-node` 和目标 root；状态回包同时带来源 ProjectID、目标 ProjectID/root | 两个临时服务拥有相同 ProjectID、不同 node/root；只对映射目标 root 查询/写入 | 目标 root 与回包/回执一致；来源端同名卡数为 0 |
| 委托有效 | 状态及写工具都经过来源回合和 read target 检查；writer 重查后接受模拟有效委托 | 目标任务由目标服务创建；选型由目标服务更新 | 状态返回目标标识；新卡只落目标库 |
| 委托失效 | 下一来源 turn 中分别模拟目标委托失效，并在工具已下发后撤销来源 read grant；状态/写入均必须报错 | 目标任务数与选型保持原值 | 两类拒绝时 create/select 回调副作用计数不增加 |
| 目标不明确 | 提交未登记的 root；handler 必须报错 | 目标库无对应新卡，选型不变 | 不允许按同名 ProjectID 猜目标 |
| 断线重连、丢回执重放 | 首次调用后模拟回执丢失；同 turn 原请求在离线时失败，恢复后以原工具参数重放 | 第一次创建回执记录 `replay=false`；重放记录同 request ID、root、task ID 且 `replay=true` | 目标该名称卡数为 1，来源为 0；重放回包标记 replay；不生成第二张卡 |
| peer 选型 | 选型工具发生在来源当前 turn 内；来源回合配置保持原模型 | 已完成目标当前回合仍为原配置；目标下一回合使用 `codex/peer-test`；同一目标服务的另一项目配置不变 | 目标选型只写目标 ProjectRef 的下一回合配置 |
| turn 结束后旧 handler | 已完成来源 turn 的 handler 再调用返回 `ErrProjectContextTurnInactive` | 不再收到目标写请求 | 来源失效回合不能复用旧工具 |

## 复跑

```bash
go test ./server/internal/mindfs -json -run '^(TestProjectPeerStatusToolRequiresActiveTurn|TestProjectPeerWritesBoundToUserTurn|TestProjectRouterPeerValidationIsolatedTwoEnds|TestProjectRouterSelection|TestProjectEffortNextTurn)$' -count=1
```

在提交 `88062705f61b6ad9e5cf19b09668a7de11549bbe` 的测试源码上运行，`go test` 实际退出码为 **0**。记录中的 5 个目标测试各有一条 `run` 和一条 `pass`，`skip=0`；包 `mindfs/server/internal/mindfs` 有一条 `pass`，耗时 1.327 秒。隔离双端用例通过意味着其断言成立：回执丢失后原请求重放仍对应目标端一张卡、来源端零张卡。

实际 Go JSON 生命周期事件保存在 [project-router-peer-validation.go-test.jsonl](project-router-peer-validation.go-test.jsonl)，记录保留 Go 生成的时间、action、package、test 和 elapsed 字段，不含测试输出正文。核验记录：

```bash
jq -r '[.Action, (.Test // "PACKAGE"), (.Package // ""), (.Elapsed // "")] | @tsv' docs/analysis/project-router-peer-validation.go-test.jsonl
```

被测测试文件 SHA-256：`11b6908a4fbd4c2d2a91a84e0ac0ae5535bf7e6616e4458c86cb0ca22a7028d2`。复跑时应检查五个精确测试名均有 `run`/`pass` 且没有 `skip`，包有 `pass`，并以 `go test` 进程退出码为最终命令状态；JSONL 是本次运行记录，不替代复跑。

## 覆盖边界

- 这是**隔离双端夹具 + 模拟中继**：两端是独立服务和临时库，但中继、委托过期、断线与重连由本地测试逻辑模拟。
- 不是生产 relay 的**真实跨节点**验证，也不是 Codex/Claude 客户端经真实节点执行工具的**真实协作**验证。
- 未验证节点进程重启、relay 连接身份重建的生产握手、跨进程持久回执传输或真实委托签发/撤销链路。
- 目标无法唯一映射、离线和失效委托路径仅断言拒绝及本地副作用；不推断线上错误码、重试策略或投递时序。
- 此记录证明本工作树此次本地 Go 运行结果；不声称独立复核者已执行该命令或认可运行结果。
