# Live Compact 第二期：缓存前缀重建估算与净收益组合选择

> Scope IDs: G-WTT（claimed 2026-12-22T16:44Z）

状态：已完成（本地提交；未 push、未部署、未重启、未修改线上配置）。

## 目标

在第一期（热缓存净节省批量提交）基础上，把普通热缓存折叠的候选选择从“全量按块排空”
升级为确定性组合选择：依据最早修改位置、上一轮 usage 与候选块位置估算缓存前缀重建量，
选择估算净收益（折叠净节省 − 重建量）更好的候选组合；无可靠缓存数据或非普通热缓存触发
时严格回退第一期策略。保持第一期已有门槛、滞回、冷缓存积累、紧急窗口绕行、最近轮次与
尾部保护、粘性复用、归档失败回退，以及 Messages/Responses/其他适配器语义不变。

## 设计

- **估算模型（无价格表/模型识别）**：缓存前缀重建量按 token 估算，不涉及计费定价。
  `context_tokens` 取上一轮实际 usage（`LastContext`），可缓存前缀取
  `min(LastContext, LastCacheRead + LastCacheCreation)`；按 `len(body)` 将被改写起点
  `earliest` 线性映射为 `prefixTokens = round(context * earliest / len(body))`，
  重建量 = `clamp(cachedPrefix - prefixTokens, 0, context - prefixTokens)`。
- **可靠缓存数据**：`!CacheUnknown && LastContext > 0 && (LastCacheRead + LastCacheCreation) > 0`。
  不可靠时回退第一期全量排空策略，并在结果/账本中把估算标记为缺失（`-1` + 来源）。
- **组合选择**：仅对政策原因为普通热缓存净节省（`PolicyNetSavings`）且缓存数据可靠时启用。
  候选项按 span 起点排序；扫描每个后缀起点 k（确定性、非指数枚举），按第一期
  `MaxNewBytes`/`MaxChunksPerEvent` 规则打包，要求总字节满足 `MinFoldBytes`，
  评分 = 后缀净节省之和 − 以该后缀最早位置估算的重建量；同分按净节省、字节数、
  更早起点确定性决胜；所有非正收益组合都不提交（保留待提交状态与延迟原因）。
  同一次事件多个候选共享的重叠后缀只按最早修改位置计一次重建成本。
- **回退与保护**：冷缓存/大块/窗口紧急/未测量策略、缓存数据不可靠，或测试/离线对照里
  显式启用的第一期选择模式，都走原第一期分块全量排空；预览与实际执行共享同一选择函数，
  预览不渲染指针、不写归档、不改请求体。
- **诊断**：结果、日志与账本增量记录选择策略、估算重建量、估算来源/最早估算位置、
  估算净收益、选择评估次数与耗时；账本同时记录实际观测重建量（响应 usage 的
  `input + cache_creation`，缺失为 `-1`），估算与观测字段分开，缺失原因明确。

## 测试与离线对照

- `server/internal/agent/fold/phase2_engine_test.go`：估算公式、组合选择、重叠后缀只计一次、
  可靠数据缺失回退、非热触发回退、预览/执行一致与预览不写归档、故障回退等。
- `server/internal/agent/proxy/live_compact_phase2_test.go`：Messages/Responses 路径账本
  区分估算与观测、缺失标记、回退与保护规则。
- `server/internal/agent/fold/offline_phase2_test.go`：可重复离线回放（合成负载，明确不是
  生产观测），对照第一期（Phase 1 固定全量选择）与第二期组合选择，输出折叠频率、净节省、
  重建成本估算、上下文峰值、选择耗时。
- 更新 `docs/upstream-customizations.yaml` 与 `docs/plans/PLAN_HISTORY.md`，完成后归档本计划。

## 已知限制

- 估算依赖字节位置线性映射到 token，受 JSON 结构与 tokenizer 差异影响，是近似而非实测；
- 无可靠 usage 时不估算，回退第一期策略；
- 不引入模型识别、定价/阶梯计价、剩余寿命预测或首次工具结果精简；
- 仅本地提交；不 push、不部署、不重启、不修改线上配置。