> Scope IDs: G-WTS、G-WTU、G-WTV、G-WTX、G-WTY（沿用 Live Compact 现有分组）
> 状态：已完成开发验收并归档，待部署观察

# Live Compact 第五期

基线 63c66694。近期 Claude Code 1973 条新格式折叠账本均无窗口，Codex 4852 条中 4697 条无窗口，155 条为适配器默认值。94 次普通净收益提交均缺可靠缓存数据。账本只覆盖部分请求，不能直接推算节省金额。近期样本过 100k 后剩余请求中位数分别约 13 和 170.5，有右删失。先补观测与归因，再用留出回放选值。

主控负责共享计划、登记清单、跨包挂点、验收和本地集成。每项由独立 MindFS 工作流的 Codex gpt-6.1-terra high 新会话实现，工作树 .worktree/lc5<小写字母>-1224，分支 feat/lc5<小写字母>-1224。首批 A、B、D 并行，主控验收 A、B 的实测窗口与样本接口、合入后再派 C、E。D 单独验收。所有路径相对 server/internal/agent，先写失败回归再改，执行各项 go test -p 1 -count=1 和针对性 -race，按项目规范本地提交并回报实测、差异与未覆盖项。越界或身份不符停止相关写入并回报。禁止改 Router、权限、生产配置、其他工作树，禁止外发、付费测试、推送、部署、重启或自行合入。

## 5A 窗口实测与传递（G-WTX）

从 Codex usage 的 model_context_window 和 Claude ModelUsage 沿会话、Pool、Proxy 送到 fold.Request.WindowTokens，并传来源。优先本次实测、同会话同代有效值、显式配置、Claude Code 200000 / Codex 258400 兜底。实测 475000 也要保留，适配器 272k 默认不能冒充实测。无效值、迟到旧代、跨会话、重连、原生压缩前后、运行时切换与并发都要测。清过期用量，区分窗口与用量，热路径无网络。

写区为 agent 内 codex/claude 用量事件与会话、pool 的窗口传递、proxy/{register,session_state,live_compact_fold_request}.go、fold/adapter.go 的窗口字段、专属 window 文件与测试。保持请求校准调用可用，不改启动权限或缓存逻辑。 测试包为 `./server/internal/agent ./server/internal/agent/codex ./server/internal/agent/claude ./server/internal/agent/proxy ./server/internal/agent/fold`。

## 5B 缓存样本归因与乱序保护（G-WTV）

请求发出时绑定本次估算、代次、epoch 和序号，回包仅更新匹配主请求的校准与缓存状态。覆盖并发乱序、辅助请求、重新注册、跨压缩、解析失败和预期重写 miss。区分热、确认冷、未观测、缺字段、重写后预期 miss。单次零读不确认冷，缺字段不当零。实有数据才记 Codex cache read/write/TTL，区分普通输入、写入及可归因增量重建。通过现有 fold.Session 暴露保守快照给 5C，未知禁止全量新批的选择逻辑归 5C。

写区为 proxy 内 usage*.go、live_compact.go 的 liveCompactState、live_compact_{calibration,session_snapshot,usage_tracking,turn,ledger}.go、对应上游请求/回包 handler、专属 cache sample 文件和测试。可把新状态放在 liveCompactState。不得改 5A 的 session_state、live_compact_fold_request、register、fold/adapter.go，跨界挂点交主控。 测试包为 `./server/internal/agent/proxy`。

## 5D 首次工具结果安全精简（G-WTU）

扩展确定性首发精简，覆盖重复日志、列表、grep、测试构建和重复内容。验证中段唯一错误和上下文完整可见，源码首读、研究和证明、未知结构、全文与范围回读原样放行。覆盖归档可复原、归档失败原文、指针稳定无嵌套、跨会话隔离、预览零写入，提供前后体积和反例。

写区为 fold/first_forward*.go、proxy/live_compact_first_forward*_test.go，仅限这些文件。 测试包为 `./server/internal/agent/fold/... ./server/internal/agent/proxy`。

## 5C 按窗口与净收益择时（G-WTS）

去掉未知窗口统一 160k 规则。采用计划中的候选值和已验收的窗口、缓存接口。未知保守延后普通新折，保留 sticky、首发、已有安全应急。压力区只处理合格历史工具结果，有界且有滞回，不反复提交小批。普通批最终渲染后与归档失败后重算实际净节省和重建代价，预览一致。

写区为 fold/{policy,select,config,engine,preview,cold}.go、专属策略文件与测试。 测试包为 `./server/internal/agent/fold/... ./server/internal/agent/proxy`。

## 5E 全请求元数据与离线回放（G-WTY）

增加与既有折叠账本、chip 分离的有界异步元数据观测，覆盖可观测主请求含未折叠。含窗口来源、代次、估算/实测、保护/候选、缓存状态、代价与原因、新折/sticky/首发/回读、压缩边界、丢弃计数。无原文、路径、命令、身份凭据。实现可复现的离线矩阵和会话留出，区分真实、模拟和精确回放。

写区为 proxy 的观测挂点与专属诊断文件、离线 replay 工具和测试。不得改 5C 策略文件。 测试包为 `./server/internal/agent/proxy ./server/internal/agent/fold/...`。

## 参数与验收

只按 harness 和有效窗口决定参数，不识别后端模型、不加价格阶梯或寿命预测。不发送提前 /compact，保留手动、原生和真实溢出兜底。Claude Code / Codex 普通 70k / 80k，确认冷 50k / 60k，压力 150k / 230k，其他实测窗口按比例适配并保留余量。普通新批需净省 S ≥ 8192，间隔 ≥ 10 请求，保护最近三轮，S − λR > 0，R 为剩余缓存重建量，λ 分别为 2 / 0.5。缺估算不当免费。

离线比较线上版本、基线及候选。普通线 50/60/70/80/90/100/120k，λ 0.25/0.5/1/1.5/2，读价比 0.02/0.05/0.10，重建价比 1/1.25/2.5。按会话留出、分节点/负载/冷热统计。目标为原生压缩前中位请求数 +20%、等价输入成本 −10%、增长 −15%，P95 处理开销增幅 ≤10%。安全误改、错误窗口回退和跨会话泄漏为零，决策来源可追溯。样本不足明确标注，模拟不作线上结论。主控复跑 go test ./server/internal/agent/fold/... ./server/internal/agent/proxy ./server/internal/api/usecase ./server/app ./cli/cmd -count=1、竞态、文件长度及 make check-upstream，跟踪既有 7 项登记问题。

## 派发回执

主控按任务键记录任务、Run、执行节点与验收证据。仅有排队回执不代表已启动。

第一批基于 ca53440d，三树均已通过 fold/proxy 的 Window 冒烟。各图已 dry-run，草稿与任务首条输入逐一比对一致。图在主控目录 `.worktree/lc5-dispatch-1224/<工作流 ID>.json`，可从对应任务首条输入复核。2026-12-24 16:41 CST 三项路由各应用一次 run_workflow，任务均为 running。表中记录请求版本与实际工作流运行，节点会话和交付另验。

| 项 | 任务 | 工作流版本 | Run | 提交图 SHA-256 |
|---|---|---|---|---|
| 5A | #245 `task_a0ed32f002d23aab` | `mindfs-lc5a-1224:draft-r1` | `run-4ea30abc45121186` | `9a4c3156b18cd8a2041e28651ed19b3bc8a1144c9ced50ae0f702219b256b577` |
| 5B | #246 `task_1cda9269eb721ff1` | `mindfs-lc5b-1224:draft-r1` | `run-d3046bc893aead06` | `3370bdb19c22e96efd716756a7df265f17dfd5fe1673675cc4ce4108afce5071` |
| 5D | #247 `task_bac14a4d106dc2cb` | `mindfs-lc5d-1224:draft-r1` | `run-11e93bdbae8ab897` | `3caa15bdd361c100c80e056079695dddb93a3a02fe09ed309f64df54ca5095ee` |

### 2026-12-24 首批验收与共享接口

- 5D 交付 098942ff。主控增加局部重复夹唯一结论的失败回归，改用全文周期校验，25c521eb 已合入。重复报告请求体 68754 → 2509 字节，归档原文 67682 字节。fold/... 与 proxy、首次转发竞态通过，#247 已回读 success。
- 5A、5B 原树尚未编译通过，沿原任务提交纠偏。主控从 5A 窗口草案和 5B 样本状态定义提取共享接口，单独集成和测试。5C、5E 以集成分支的 Request.WindowTokens / ContextWindowTokens、Engine.ResolveWindow、Session.CacheState、Outcome.Window / WindowSource / CacheState 为准。接入层保留原任务，5A 可补会话事件、类型和必要的更新钩子，5B 可补适配器 usage 解析。主控合入时统一复用共享接口。
- 接口验收覆盖 475000 实测优先、同代历史、配置、两种默认窗口及缓存状态转换。全套 fold/...、proxy 和窗口、缓存、并发、代次、冷折叠针对性竞态通过。第二批可以基于这些接口开发。最终合入仍要求真实会话事件贯通、缺字段识别和并发响应归因通过，禁止将中间版本部署或把它当成生产数据。
- 本轮起点 924409e7 的 check-upstream 有 8 项既有缺口，含会话尾行时间测试登记。验收比较增量。

### 2026-12-24 第二批派发

共享接口基线 65b38116。两棵独立树均已通过窗口和缓存接口测试。19:27 CST 回读两项任务均为 workflow/running，均有一次已应用的 run_workflow，首条任务消息所含图与已核验的草稿一致。此处记录运行回执，实际交付与节点身份另验。

| 项 | 任务 | 工作流版本 | Run | 提交图 SHA-256 |
|---|---|---|---|---|
| 5C | #252 `task_7d9b7c4c260d6cf4` | `mindfs-lc5c-1224:draft-r1` | `run-84a098c0165121b5` | `0913e00e61a0d024ccf8a8fc6972ffc076603c7f0ffb46b374e72f8bd14cbc0a` |
| 5E | #253 `task_d65b6ab16f0f2ea4` | `mindfs-lc5e-1224:draft-r1` | `run-815dfaac438eabb9` | `0dd308800e27d43665481fc9989f0038416e785061be6137abe920d3774c5190` |

主控在该基线复跑 fold/...、proxy、api/usecase、server/app、cli/cmd 均通过。19:24 Router 探针报告 #245 和 #246 的会话均存活并正在回复，尚待原树提交。5C 可改 proxy/live_compact_phase1_test.go 的阈值断言，5E 避开该文件。合入 5A、5B 时复核共享接口仅保留一份，尤其核验缺字段不能误报 confirmed_cold，旧代响应不能改变窗口或缓存快照。

## 五期集成验收

| 任务 | 本地集成与修复 | 验收依据 |
|---|---|---|
| #245 5A | 原树未提交，主控接收窗口事件、修正重连与迟到回调，合入 ea4f1e89、e333d790 | 两类 SDK 的事件经 Pool 到 Proxy。475000 实测窗口优先，同代复用，跨线程、重注册和压缩边界隔离 |
| #246 5B | 节点 48a2a00f，集成 98903636 | 乱序、旁路和过期回包不改变主请求样本。零读、缺字段和重写后预期 miss 分别记录。账本保留普通未缓存输入与写入量，写入量不能直接等同于改写造成的额外成本 |
| #247 5D | 098942ff、25c521eb | 首发精简和反例回归通过，夹有中段唯一结论的局部重复原样保留 |
| #252 5C | 以原树未提交草稿为参考，主控按共享接口补齐并验收 c7d0cf29 | 真实代理阈值、显式覆盖、预览与执行、冷缓存、未知证据、重建代价、部分归档失败和压力滞回回归通过 |
| #253 5E | 节点 c4b49237，集成 5e199411、808ca8ef，补测 ca1b1a0f | 主请求元数据队列默认 256，文件上限 10000 行或 8 MiB。按会话留出，在 630 个参数与样本集组合上模拟独立热批次。缺少可比较的净省或重建估算时计入未知 |

5C 的普通线和冷线允许配置覆盖。Claude Code 与 Codex 的普通热批按半个 token 的精度比较，收益为零时延后。压力区沿用 10% 回落带，单次候选字节上限取配置和 256 KiB 中较小值，区内再次小批须等到间隔满足。已有超大块应急独立。其他适配器保留已知窗口规则。没有新增主动会话压缩。

### 验证与上线观察

- 在集成树按计划以 GOMAXPROCS=2、-p 1、-count=1 验证 agent、claude、codex、fold/...、proxy、api/usecase、server/app 和 cli/cmd。针对窗口、缓存样本、压力、归档失败、首次精简、元数据及并发路径运行 -race。
- 本地基准 `go test -p 1 -run '^$' -bench '^BenchmarkMetadataRequestPath$' -benchtime=500x -count=5 ./server/internal/agent/proxy`，GOMAXPROCS=2。8 轮合成工具输出，每轮 16000 字节，在同一版本 shadow 模式交替开关观测。5 轮 P95 取中位数，关 2.590 ms，开 2.624 ms，增幅约 1.3%，开启侧 2500 请求零丢弃。最初分组顺序采样的 3 轮中位数为 2.737 / 3.026 ms，受时段波动影响。基准包括折叠规划、样本绑定和入队，不含上游网络与最后的后台排空。
- 本地完成开发验收和五个任务归档。未部署，原生压缩前请求数、等价成本、增长和生产 P95 仍待上线后按节点、harness 和负载对照。矩阵只能评估已观测且有估算的批次，无法从一次改写推断后续会话轨迹。暂不派发下一轮调参任务。
- 集成前后 `make check-upstream` 仍报 8 项既有问题。gitview/git_command.go 未登记，G-ZR 两处锚点失配，G-WUA 四个测试和 G-WUB 一个测试引用失效。五期无新增缺口。
