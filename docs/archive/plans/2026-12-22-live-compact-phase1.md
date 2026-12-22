# Live Compact 第一期：热缓存净节省批量提交

> Scope IDs: G-WTS（claimed 2026-12-22T15:08Z）

状态：已完成（本地提交；未 push、未部署、未重启、未修改线上配置）。

## 目标

降低热缓存会话中由小规模新折叠引发的上游前缀缓存重建，同时保持：

- 原有折叠存档与指针卡可恢复性不变；
- 超大小块、已知窗口紧急压力仍可绕过批量限制；
- 冷缓存维持保守择时并沿用同一批量提交规则；
- 不改模型识别、价格表、阶梯计价、按模型分支和寿命预测，不做首次发送精简或候选组合优化。

## 策略与配置

普通热缓存请求的候选按当前请求快照重算，避免重复计数；累计净节省扣除指针卡成本。
新候选提交需同时满足 `pending net >= NetSavingsTokens` 和自上次提交后的请求数
`>= BatchInterval`。试运行默认值沿用现有配置体系：

- 普通 rail：100000 tokens（未改）；
- 最低净节省：`NetSavingsTokens = 8192`；
- 批量间隔：`BatchInterval = 10` 次请求；
- 回落目标：沿用 `KeepTailTokens = 20000`。

新增配置支持 `live_compact.net_savings_tokens` / `live_compact.batch_interval`，
以及对应 harness 覆盖和 CLI 启动 flag。超大小块和已知窗口的 90% 紧急压力可绕过
净节省与间隔限制。缓存状态未知（含使用量缺失）时按保守路径处理；新折叠提交后的
预期缓存未命中共用一次抑制标志，不把自身改写误记为新的冷缓存信号。状态按会话与
压缩 epoch 隔离。

## 诊断与测试

账本与日志新增本请求新折叠/粘性净节省、候选累计与待提交数量、策略/延迟原因、
最早修改位置、提交后请求数、批量间隔、回落目标、窗口与紧急阈值，以及改写前后
缓存可用性、上下文、读写量与缺失原因；既有字段保持兼容。

测试覆盖：

- `server/internal/agent/fold/{policy,phase1_engine}_test.go`：热/冷/未知、跨请求
  累积与防重复计数、迟滞、紧急绕行、会话隔离、粘性复用、故障回退、预览一致性；
- `server/internal/agent/proxy/live_compact_phase1_test.go`：Messages/Responses
  集成路径、缺失 usage 与折叠后期望未命中、窗口紧急诊断、账本兼容、会话与 epoch 隔离；
- `server/internal/agent/fold/offline_compare_test.go`：确定性合成负载离线模拟。

## 离线对照（模拟，不是生产测量）

`go test ./server/internal/agent/fold -run TestOfflinePolicyComparison -v` 在固定
120 请求合成负载上对比旧即时策略（net=1, interval=1）与新默认策略（net=8192,
interval=10）：新策略降低新折叠事件与小折叠事件占比，同时提高上下文峰值；详细
指标见测试日志。该结果仅说明策略行为方向，不能替代线上流量测量。

## 已知限制

- 仅实现第一期，不含首次发送精简、候选组合优化、模型识别或寿命预测；
- 未知窗口（包括未提供窗口信息的 adapter）不触发窗口紧急绕行；
- 策略数值为初始试运行值，需后续在获授权的环境中用真实遥测校准；
- 未 push、未部署、未重启服务、未修改线上配置。