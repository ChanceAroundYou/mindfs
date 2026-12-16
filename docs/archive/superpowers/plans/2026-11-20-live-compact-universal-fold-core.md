# Live Compact 通用内核 + Codex 适配器 实施计划

> **ARCHIVED — 历史执行记录**（本文档为压缩后的历史摘要，不再指导执行）。
> 设计 spec：[../specs/2026-11-20-live-compact-universal-fold-core-design.md](../specs/2026-11-20-live-compact-universal-fold-core-design.md)。
> 完整执行流水见 [PLAN_HISTORY.md](../../../plans/PLAN_HISTORY.md) 与 git 历史。

**Goal:** 把 live compact 抽成协议无关的 `fold` 内核 + 每 harness 一个 `Adapter`，并新写 Responses 适配器让 Codex 会话获得与 Claude 同等的折叠、账本与胶囊。

**Architecture:** `server/internal/agent/fold` 持有配置、估算、候选资格、预算、渲染、存档、承诺集、账本与冷缓存判据；`fold/anthropic` 与 `fold/responses` 各自实现 Scan/Text/Splice/Usage/Guard/Window；`proxy` 退化为传输层与每会话状态机。迁移按「纯移动 → 等价接缝 → 新适配器 → 注入 → 收尾」五段推进（Task 0–15），每段独立提交且门禁全绿，提交带 `Scope: G-MN`。

**Tech Stack:** Go 1.26（`$HOME/.local/share/go`）、标准库 `net/http`/`encoding/json`、`github.com/pelletier/go-toml/v2`、`github.com/openai/codex-sdk-go` 经 `server/internal/agent/codex` 封装。

## 全局约束（节选）

- 门禁 `go test -count=1 ./...` + `go build ./server/...` 全绿；前端改动才需 `tsc` + `vitest`。
- 任何 Go 文件（含测试）≤ 500 行；新行为先 RED 后 GREEN，关键守卫做变异验证。
- 不静默吞错；工作区共享，只 `git add` 本任务点名路径；本机 `sudo systemctl restart mindfs` 仅用户执行。
- 凭据只从 `~/.config/mindfs/api-providers.json` / 子进程环境读取，绝不打印或写进共享配置。
- 语义不变量：`mode=off` 零解析成本；`DISABLED` 急停文件 1 秒生效；隔离 ConfigDir 会话只观测不折叠。
- Anthropic 侧阈值与行为零变化；Codex 默认阈值 `rail=200000 / target=60000 / cold_rail=120000 / keep_rounds=3 / keep_tail=32000`。

**Review Focus**（补测试钉住的易踩输入）：畸形/截断请求体必须回退原始 body 逐字节转发；`reasoning` 的 `encrypted_content` 不得重编码；`custom_tool_call_output.output`（数组）与 `function_call_output.output`（字符串）两种形态都要认；开放工具轮次永不折；`store:true` 或带 `previous_response_id` 的请求显式拒绝改写。

## 交付模块（`server/internal/agent/` 下）

| 路径 | 职责 |
|---|---|
| `fold/` 内核 | `config.go`（配置/三态开关）、`types.go`（中性类型）、`adapter.go`（`Adapter`/`Session`/`Request`）、`engine.go`（`Engine.Fold` 13 步流水线）、`gate.go` / `plan.go`（预算与候选）、`estimate.go`、`walker.go`（字节遍历）、`archive.go`（内容寻址存档）、`pointer.go` / `pointer_cache.go`（渲染与缓存）、`commits.go` / `commit_log.go`（承诺集持久化）、`ledger.go`（账本与 `ContextSaving`）、`cold.go`（冷缓存三信号）、`splice.go`（通用字节拼接）、`preview.go`（shadow 预演）、`json_literal.go`、`error_text.go` |
| `fold/anthropic/` | Messages 适配器：scan/pair/splice/usage/guard，`anthropic.New()` 返回 `fold.Adapter` |
| `fold/responses/` | Responses 适配器：scan/pair/splice/usage/guard，编译期完整 `fold.Adapter` |
| `proxy/` | `provider_route.go`（`/c/{provider}/v1` 转发）、`thread.go`（thread 身份 + `SignalCompact`）、`live_compact_fold_request.go`（每会话状态机）、`fold_alias.go`（类型别名保持调用点不变） |
| `pool_codex_proxy.go` / `pool_open.go` | provider 发现、`-c` 注入、thread 注册、compact 信号 |

## 执行顺序与依赖

```
Task 1 → 2 → 3 → 4 → 5 → 6 → 7 → 8   （P1/P2：内核与 Anthropic，行为零变化）
                                  9 → 10 → 11   （P3：Responses 适配器）
                                              12 → 13 → 14   （P4：注入与信号）
                                                          15   （P5：配置与验收）
```

Task 2/3/4/5 之间无代码依赖，可任意顺序执行，但都须在 Task 6 之前完成（Engine 落地前提）；Task 2+3 实际合并执行（见下）。

## 各任务结论（执行于 2026-11-20，均门禁绿）

- **Task 0（折叠覆盖率修复，先行）**：生产取证发现三缺陷并全部修复——① 每块门槛改按指针实际节省字节（`foldMinBlockSavings = 1024`，实际可折下限约 3 KB），`min_block_tokens` 收窄为失败结果（`is_error`）的候选门槛；② 候选为空时仍执行 `decideFoldBudget` 并把投影写进 `gate_projected`（decision 记 `no-backlog`）；③ 冷信号拆成 `peekColdFold`/`consumeColdFold`，有候选才消费，超 `cache_ttl_seconds` 自动过期。新增 5 条用例 + 5 处变异验证。
- **Task 1（fold 包骨架与配置迁移）**：`fold/config.go` 承接 `Config`/`Normalized`/三态开关；archive 默认值（7 天 / 2 GiB）搬入内核；`proxy/fold_alias.go` 用类型别名零改动调用点；`fold/imports_test.go` 钉住内核不依赖任何 harness 传输。
- **Task 2+3（合并执行：存档/渲染缓存/承诺集/提交日志）**：不能按计划顺序拆开——`sweepProtected` 的保护集来自提交日志，先移存档会让内核反向依赖 proxy。四文件一起 `git mv` 进 `fold/`；会话文件名哈希抽成 `fold.SessionFileName`。
- **Task 4（账本与 `ContextSaving`）**：`fold/ledger.go` 承接账本存储、汇总与用量来源常量；唯一偏离是 `Write` 返回 `error`，调用方显式忽略保持「诊断写失败不阻断请求」。JSON 契约与胶囊字段一个没动。
- **Task 5（估算/指针渲染/冷判据）**：`walker.go`/`estimate.go`/`pointer.go`/`cold.go` 落地。两处必要偏差：`ColdSnapshot` 增 `CompactedAt`（表达「旗标超 TTL 作废」）；`EncodeJSONStringLiteral` 抽进内核（Responses `Splice` 也要用）。
- **Task 6（中性类型 + `Adapter` + `Engine`）**：六内核文件落地；`Fold` 13 步，承诺集只在 splice + 校验都通过后才 `CommitAll`（比旧 planner 更严）。两处偏离：① `Adapter` 增 `Encode`，`Replacement.Literal` 是已按线格式编码的字面量（缓存与「指针必须比原文小」的判定都在线字节上做）；② `gate`/`plan` 与 proxy 旧版暂并存到 Task 8，避免一个提交同时改两边失去等价性。
- **Task 7（Anthropic 适配器）**：无单独 `wire.go`；`GuardVerdict` 增 `UnknownModel`（每会话去重住在 proxy）；`Usage` 归一化口径与账本逐项相同。等价性测试 5 个夹具钉住空 splice 逐字节不变、扫描与 `encoding/json` 参考解析器逐轮一致。
- **Task 8（proxy 切 `Engine`，等价替换）**：`testdata/fold_golden.txt` 五个 body 的转发 sha256 切换前后逐字节一致。内核新增 `Request.Preview` + `preview.go`（shadow 预演但不落盘）；删除 proxy 侧 8 个生产文件 + 9 个测试文件（逐条核对内核已有等价用例）。偏差：wire 观测管线三文件保留（Phase A 观测不参与折叠决策）；`fold_alias.go` 缩而非消失。
- **Task 9–11（Responses 适配器，提交 `45ef4bb2`/`0dbd6216` 等）**：真实抓包三个 Codex 请求均 `store:false` 无 `previous_response_id`；`custom_tool_call_output.output` 是多个 `input_text` 块；`function_call.arguments` 是编码成字符串的对象。`Guard` 恒放行（推理是不透明 `encrypted_content`，无可保护对象）。用量口径按 spec §9：`ContextTokens = input_tokens`（Responses 已含缓存）、`RewriteTokens = input_tokens - cached_tokens` 夹零；无用量显式 `Source=missing`。流式用量新增 `responses.UsageScanner`（逐行、跨 chunk 边界、单行 1 MiB 上限），折叠当轮 `io.TeeReader` 旁路扫描；带 `Content-Encoding` 的响应不扫、记 `missing` 不编 0。偏离：① 通用拼接抽成 `fold/splice.go::SpliceReplacements`，两适配器都退化成一行转发；② thread 注册点在 `GetOrCreate` 而非计划写的 `openSession`（只有赢下建会话竞争的 entry 才登记，`closeSessions` 按 entry 的 `threadID` 注销）。
- **Task 12（`/c/{provider}/v1` 路由与 provider 发现）**：转发透明（方法/query/头/体/状态码原样）；未知 provider 回 404 不回 502；`-c` 右值写成带引号 TOML 字符串；provider 名只认裸键 `[A-Za-z0-9_-]`。并发事故：Task 8 的删除曾被另一会话的提交还原导致 HEAD 编译失败，`a525caf5` 重新删除——教训是删除类提交要 `git show --stat` 确认、从干净 worktree 跑 `go build`。
- **Task 13（Codex 会话注入与 thread 身份）**：thread id 取值按真实抓包改为 `session-id` → `thread-id` → `x-client-request-id`（计划里的 `prompt_cache_key` 作废）；thread 状态复用 `sessions` 表键 `thread:{id}`；注册点在 `GetOrCreate` 而非 `openSession`；`/c/` 折叠当轮用 `io.TeeReader` 旁路扫描流式用量写账本。
- **Task 14（压缩信号接入冷折叠）**：`SignalCompact` 在 `proxy/thread.go`，锁内给 `thread:{id}` 置 `pendingColdFold` 并记时；codex 侧三处 `EventTypeCompact` 全走 `emitCompact`（先 UI 事件再 hook，nil 安全）。
- **Task 15（配置覆盖 + 端到端验收）**：`fold.Config` 新增 `Harnesses map[string]HarnessOverride` 与 `ForHarness`（覆盖为 0 的字段回落全局值，`enabled=false` 把 `mode=on` 降为 `shadow`）；`proxy.Server` 按 harness 缓存运行时，Codex 存档/账本落 `<config-dir>/context/codex/` 与 `.../codex/ledger/`。端到端验收第一次就打出真缺陷：Codex 每个输出都是**两个** `input_text` 块，`PlanCandidates` 要求 `Parts==1` 导致全部跳过、零折叠——修复为「只折最大的那块」（`largestPart`），并加 `renderSkipFolded` 指针守卫与 provider 观测日志行（`ShortToken` 保留 `thread:` 尾 8 位）。修复后验收：重负载会话胶囊 `requests=9 / max_saved_bytes=48746`，指针可读回；`enabled=false` 反向验收零折叠。HEAD 复验（`e27f8a84`）：19 次块提交、胶囊 `requests=46 / max_saved_bytes=244126 / usage_missing=0`，fixture 移走后模型按指针打开存档答对行内容，存档 0600、commit log 反查 `missing=0`。

## 明确不做（能力边界）

- ACP agent 适配（需逐个探针验证协议与 `*_BASE_URL` 支持）、`/chat/completions` 适配器。
- 接管 Codex 自有 `remote_compaction_v2`：只消费其 `EventTypeCompact` 事件。
- ChatGPT 官方登录直连（`default` profile）最初只观测不代理折叠——该边界后来被 B11（2026-11-21）产品化，见下。

## B10 指针瘦身、保护尾部收紧与「多块一起折」取证（2026-11-20）

- **指针瘦身**：六行卡片压成单行标题 + 单行页脚，重负载语料 881 → 765 B；稳态收益约占 body 的 1%（历史按 0.1× 缓存计价，收益有上限）。
- **保护尾部 32k → 20k**：代码默认改 20000，但四节点 `config.json` 显式钉 `keep_tail_tokens: 32000`，代码默认对它们不生效；尾部降到 20k 后 `target_tokens=20000` 才真正约束折深（此前惰性）。实测尾部收紧只省 0.9%（在三臂方差内）。
- **多块一起折不可行**：`tool_result`/`custom_tool_call_output` 逐条与调用 id 配对，一条折叠只换一个 JSON 字面量的字节区间；N 块并一张必然改结果条数，`verifyConversation` 拒绝、上游 400。已实现的多块形态：一次事件折多块、一结果多 part 只折最大块。1024 字节下限几乎不吃候选（92 个真实请求体里仅 2 块落在下限之下）。

## 成本 A/B 与官方登录复验（2026-11-20 深夜，隔离实例 7460）

同一负载（6 条 `sed -n` 各读 300 行，最后答 charlie 第 0001 行），三臂各自全新会话：

| 臂 | 请求 | input | cached | cache write | 墙钟 |
|---|---|---|---|---|---|
| control（rail=1,000,000 即不折） | 7 | 282,082 | 228,299 | 53,762 | 38.7s |
| fold（rail=20,000，强制短会话也折） | 8 | 179,885 | 109,610 | 70,251 | 44.5s |
| official（ChatGPT 登录直连） | 7 | 286,061 | 232,960 | 0 | 34.5s |

- **结构生效**：fold 臂第 3→4 请求间首次折叠（6 块、末轮 `saved_bytes=120,792`），每轮 input 增量从 ~8.7k 降到 ~0.65k，总 input **−36%**。
- **短负载不省钱**：省的是 0.1× 缓存读、花的是全价缓存写，折算约 **+6%** 成本（OpenAI 口径）/ +9.7%（Anthropic 口径）——折叠发生在第 4 个请求只剩 4 轮摊薄；交叉点在会话长度 ~70k tok 附近，生产默认 rail=100k 时不触发。
- **官方登录当时拿不到折叠**：`-c model_providers.openai.*` 被 codex 拒绝（保留内置 provider ID），是能力边界而非取舍；生产 Codex 侧只有切到 llmux profile 时才走代理折叠。
- **副作用已恢复**：隔离实例第一次启动把 llmux profile 渲染进真实 `~/.codex/config.toml`，已还原为 513 字节；之后改用独立 `CODEX_HOME` + symlink `auth.json`。

**官方登录反代 spike → 产品化（B11，2026-11-20/21）**：在本地覆盖段声明自定义 provider（`requires_openai_auth=true`、`wire_api="responses"`）后，codex 会把 ChatGPT Bearer（JWT）+ `chatgpt-account-id` 打到自定义 `base_url`，body 仍 `store:false`——可折条件成立。12 次 `sed`（3400 行）A/B：控制臂 input 857,842 / 末轮上下文 115,920；折叠臂 input **357,557（−58%）** / 末轮上下文 **33,211** / 11 块 `saved_bytes=241,000`，答案逐字正确、零错误。订阅制下省的是窗口与自动压缩次数，不是账单。产品化缺口两个：`codexsync` 拒绝共享 profile 里的 `[model_providers]`（provider 只能来自本地覆盖段或 MindFS 注入）；ChatGPT 后端是 `/backend-api/codex`（无 `/v1` 段），spike 靠一次性 shim 绕过。

**3 轮生产形态验收（2026-11-20 23:47–00:05，rail 100k / keep_tail 20k）**：

| 臂 | 工具调用 | 折叠 | 累计 input | 末轮上下文 | 答案 |
|---|---|---|---|---|---|
| 不折（rail=1M） | 24 | 0 | 1,646,131 | 216,397 / 258,400（84%） | 正确 |
| 折（生产默认） | 28 | 18 事件 / 20 块 / saved 438,200 B / 零 archive 错误 | 1,279,137（−22%） | 109,718（−49%） | 先答「无法确认」，被要求后才正确 |

上游全程零错误，折叠后的请求（含 20 个指针块、每轮 sticky 折回）被官方后端正常接受。指针可读：模型引用了卡片上的归档文件名并按提示读到第 0400 行答对——首答失败是**模型行为**（宁愿说无法确认也不主动开 archive），由此促成页脚文案写硬。

**B11 产品化四处改动（2026-11-21，全部先 RED 后 GREEN + 变异验证）**：① ChatGPT 登录自动注入 provider（`readCodexProviderConfig()` + 纯函数 `planCodexRouting` 合成 `mindfs-chatgpt`，只在选中项是内置 `openai` 且 `codexChatGPTLogin()` 为真时改选，用户显式选别的 provider 绝不动；登录判定只看 `auth.json` 形状，凭据值不出函数）；② 路径形状跟随上游（`RegisterProvider` 记录 base 是否以 `/v1` 结尾，`ProviderProxyURL` 据此给带或不带 `/v1` 的地址，`/v1` 上游行为逐字不变）；③ 失败开放——下发覆盖前 250ms TCP 探活，不通则整体放弃注入、直连上游；④ 指针页脚写硬。B11 修一：真实会话第一跳 404——`planCodexRouting` 在 provider 注册前调 `ProviderProxyURL` 拿不到形状退回历史 `/v1` 默认；拆开「决策」（`planCodexRouting`）与「生成参数」（`codexRoutingArgs`，注册后才执行）修复，教训：依赖注册表的纯函数不能在注册之前被调用。端到端验收（`6fc12ef6`，真实 codex-cli 0.169.1 + ChatGPT 官方登录，`CODEX_HOME` 无任何 provider 表）：注入日志 `codex official-login provider injected` + 折叠（`saved_bytes=40110`）+ sticky 渲染缓存（`fold_ms=3`）+ 指针可用（模型凭卡片 `rg` 归档答对 `field_a=9975`）全部跑通；页脚同轮改为「Read 或 shell 命令」（Codex 没有 Read 工具）。

## 部署核对与胶囊改版（2026-11-21）

- **部署核对**：四端版本逐字一致 `v0.5.5-1200-126-g6fc12ef6`，本机/WSL/fn/pc-win 全部 health 200，注入日志与 compact-strip proxy 在位。落后 HEAD 两个提交（页脚修复 `f094ada2` 与并发 G-NP `6e0fcecd`），要吃到页脚修复需重部署。
- **胶囊改版（`18245606`）**：行序先结论后明细（`本轮请求大小 474 KB → 447 KB`、`本轮节省 27 KB（5.7%）`）；字节统一 `formatBytes`、token 统一 `formatTokens` 千分位带 `tokens`、计数带「个」；删除折叠耗时行；关闭键「取消」→「关闭」；说明区压缩成一句；`history` 改「已折叠 N 次请求」（`requests` 统计的是请求数）。文案键 `badgeMessages/badgeSent/badgeOriginal/badgeFoldMs` 下线，新增 `badgeRequest/badgeBlocks/savedValue/blocksValue/tokensValue`。验证：`context-saving-chip.test.mjs` 10 条先红后绿 + 两处变异打红；`tsc -b --noEmit` clean、vitest 254 文件 / 806 通过；bundle 从干净 worktree 构建装入 `~/.local/share/mindfs/web/`，刷新即生效无需重启。

## 已知偏差 / 遗留项 / 风险

- B11 的注入路径最初未在真机端到端跑过（spike 用手写 config 等价形态），后由 2026-11-21 验收补上；`requires_openai_auth` 是 codex 0.169.1 实测的内部契约，升级需回归。上线顺序建议：本机先跑一条官方登录会话（日志出现注入行且胶囊有数字）再分发其他节点。
- 认证头必须逐字透传、401 原样回给 codex 让它刷新、代理不可达必须 fail-open 直连——已按此实现，但属长期契约依赖。
- 四节点 `config.json` 显式钉的 `keep_tail_tokens: 32000` / `min_block_tokens: 2000` 使部分代码默认值对线上不生效；改线上值需逐节点改配置并重启。
- 3 轮验收里模型宁愿答「无法确认」也不主动读归档——页脚写硬只降概率不保证。
- 部署当时落后 HEAD 两个提交（页脚 `f094ada2` 与并发 G-NP `6e0fcecd`），共享工作区有并发会话未提交改动，重部署前需先落盘或从干净 HEAD 构建。

## 配置开关（关键）

- `live_compact`：`mode`（off/shadow/on）、`rail_tokens`、`target_tokens`、`cold_rail_tokens`、`keep_rounds`、`keep_tail_tokens`、`min_block_tokens`（失败结果门槛）、`archive_*`。
- `live_compact.harness.<name>.*`：按 harness 覆盖（`enabled=false` → 该 harness 降为 shadow/只观测）。

---

完整执行流水见 [docs/plans/PLAN_HISTORY.md](../../../plans/PLAN_HISTORY.md) 与 git 历史（压缩前版本在提交 `416370ad`）。