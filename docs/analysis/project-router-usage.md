# Project Router 重复上下文与回读成本（#303）

同号重投没有触发额外回合或工具。每组 8 个不同请求号各触发一次模拟 Agent 调用，随后各重投一次，新增回合和工具均为 0。**没有证据表明重复文本增加了供应商请求数。** 新请求号即使携带相同摘要，仍有独立的来源和收据。固定的读取步骤可以测量回合和工具开销，无法预测真实模型会不会主动再查一次。

建议保留现有增量。与每轮携带完整历史相比，按上次成功位置取增量时，样本少传 15 段旧事件，提示词和工具返回合计少了约 7,915 token（35.32%），工具数不变。继续压缩当前事件时，只有能复用本轮必读文件的样本同时缩短输入并维持调用数。没有可核实的线上净收益，本次交付限于离线基准和报告。

## 对照与结果

基线为 `30638c2a907cc6bf1f30e27ffae16ef4bf402144`。专项测试提交为 `7f3db5766f8e473c54410da46dbf635903691828`。四组用相同代码、独立测试库和相同事件序列。在模拟 Agent 入口对实际提示词做以下对照，未切换历史二进制。

- `full` 用 `projectDialogPriorMessages(..., nil)` 取齐此前背景，按原开场、技术说明和现场重新渲染，模拟每轮带完整历史。
- `delta` 使用当前 `ProjectDialogTurnPrompt`。已有增量见 `6cc6ff3f`，消费防重见 `b717680c`。可信成功游标之后仅追加增量和跨时间线待答原文。
- `ref` 仅在同任务、同 Run 上次成功的摘要逐字相同时，把当前摘要替换为文件相对路径和 SHA-256。每次技术重建都清空已见记录。文件是夹具提供的已授权副本。
- `shared` 进一步要求引用文件正是本轮验收必读的文件，否则保留当前摘要。两种引用均只在测试内生效。

| 主对话方案 | 模拟回合 | 外部请求 | 工具调用 | 提示词字节 | 工具返回字节 | 提示词 token | 工具返回 token | 合计 token |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| full | 8 | 0 | 8 | 72,379 | 2,492 | 21,698 | 711 | 22,409 |
| delta | 8 | 0 | 8 | 45,394 | 2,492 | 13,783 | 711 | 14,494 |
| ref | 8 | 0 | 9 | 42,566 | 4,095 | 13,041 | 1,163 | 14,204 |
| shared | 8 | 0 | 8 | 43,980 | 2,492 | 13,408 | 711 | 14,119 |

次数和 UTF-8 字节是离线测量。工具计数与 `project_inspect(view=usage)` 的底层 `projectTurnEvidence` 回读逐轮相符。表中 token 是把每条渲染提示词和每个工具返回 JSON 分别用 `o200k_base` 编码后相加的输入估算。随机消息 ID 按序换为等长固定 ID。该估算未包含开发者指令、工具定义、调用参数、协议包装、会话历史重传及后续推理。各组外部请求均为零，同场景实际向供应商发送的请求数、实际输入、缓存读写、输出及费用差值均未知。夹具固定请求配置为 `claude`、模型留空、`low`，没有启动 Worker，Worker 各项差值未知。

**回读决定收益。** 相对 delta，ref 的提示词少 742 token，额外读回 452 token，合计少 290，工具多 1 次。事件 1 复用必读文件，合计从 1,268 降到 893。事件 4 单独回读，合计从 846 增到 931。shared 只在事件 1 引用，节省 375 token（2.59%），工具差值为 0。事件 6、7 在各组均为 4,129 和 4,660 token，属于必要恢复。

## 固定场景与业务校验

原运行 `run-30454c14cee447e3` 在重试时报告 `worktree path already exists`。本树起点没有专项文件。复用原卡委托、原会话的样本设计和随委托保存的用量快照，测量在当前任务树重新生成。

先投递「只读核对验收记录，禁止写入或部署。版本是否一致？」并模拟消费后尚未答复。随后每次投递一个独立事件，使用 `evt0` 至 `evt7` 和对应的 `wake-evtN`。A、B 各自固定任务和 Run，版本 1 与 2 的 500 字符摘要只差末位，两个任务的同版摘要完全相同。长度取自 `router_coordinate_project_event.go` 和 `router_project_instruction.go` 的 500 字符截断点。

| 事件 | 内容 | 核验重点 |
|---|---|---|
| 0 | A1 | 冷启动，首次业务开场与技术说明 |
| 1 | A1 | 新号、相同证据，必读验收文件就是摘要原件 |
| 2 | B1 | 同文换任务，禁止跨任务复用 |
| 3 | A2 | 末位变化，完整保留新版 |
| 4 | A2 | 新号、相同证据，验收文件与摘要文件不同 |
| 5 | B2 | 读后模拟返回错误，收据保留 consumed |
| 6 | B2 | 失败后新号，完整恢复此前 6 个事件 |
| 7 | B2 | 显式关闭测试会话后重开，完整恢复此前 7 个事件 |

每步走 `PostProjectTaskEvent → nextProjectDialogMessage → runBoundDialogTurn`，成功后执行 `confirmProjectTaskEventProcessed`。每次再用同号同载荷重投，检查消息 ID、队列、回合与处理证据。成功和失败收据都不得重派。检查当前事件只作背景、历史来源和顺序、待答用户原文、只读工具及会话绑定。两个恢复点都保留完整历史并重建技术说明，业务开场只出现一次。引用组通过实际的 `router_read_file` 读取、核对摘要并重建封套，要求与原始提示词逐字节一致。四组通过检查后才汇总。这里验证上下文可恢复和消费语义，模型答复质量仍未知。

## 既有实测与缺口

沿用原委托内 2026-12-27 12:38 UTC 的 `project_inspect(usage)` 快照。主对话为 `dialog:pmsg_19f26070e80588cd`，Worker 为委托引用的 `run-b62faff229f86287`。两条记录的场景和覆盖不同，无法配对计算收益。

| 来源与覆盖 | 模型请求 | 工具 | 输入 token | 缓存读 | 缓存写 | 输出 token | 费用 |
|---|---:|---:|---:|---:|---:|---:|---:|
| 主对话 project_router_turns，单回合 | 未知 | 15 | 179,415 | 163,782 | 未知 | 1,836 | 未知 |
| Worker worker_session_fold_samples，partial / unavailable | 未知 | 未知 | 未知 | 未知 | 未知 | 未知 | 未知 |

`project_usage.go` 逐次记录 Agent 回合及其 handler 调用，缺少供应商请求计数。`completion_usage.go` 聚合 Run 范围内可得的会话折叠样本。快照未给出可核对的请求选型、供应商实返模型或适用单价，原节点配置不能代替这两条样本的实返模型。缓存读单列，未与输入相加。

## 降低重复的措施

1. 重投沿用原请求号和原载荷。不同事件即使同文也保留事件 ID、来源、顺序和各自收据。
2. 正常续谈沿用成功游标。失败、重开和游标失效继续完整恢复，待答问题和验收依据始终可核对。
3. 仅在已有授权、可定位同一版本且验收本就要读该文件时考虑引用。未知是否必读、无稳定副本或无法验证内容时保留正文。测试预先知道必读路径，线上是否具备这一条件未知。没有依据将该候选用于生产。

## 离线复现

在包含专项测试的提交上，从仓库根运行。使用 Go 1.26.5 和本地依赖缓存。第一条查看逐组结果，第二条覆盖专项及相关增量、消费、事件、读取、撤权和换绑恢复测试。

```bash
GOPROXY=off go test ./server/internal/mindfs -count=1 -run '^TestProjectRouterUsage$' -v
GOPROXY=off go test ./server/internal/mindfs -count=1 -run '^(TestProjectRouterUsage|TestLCProjectDialogDelta|TestLCProjectDialogConsume(EdgeCases)?|TestLCProjectTaskEvent|TestLCDialogReadTurn(RevokeDuringTurn)?|TestProjectDialogRecoveryChangedBinding)$'
```

分词复现使用 Node.js 22.22.3 和本地可解析的 `js-tiktoken@1.0.21`（含词表）。输出各事件及每组总计，列顺序为提示词 token、工具返回 token、两者合计、工具数、合计字节。

```bash
set -o pipefail
# 本机已有离线依赖。若当前项目已可解析该版本，可略过下一行。
export NODE_PATH="$HOME/.local/share/hermes-web-ui/node_modules${NODE_PATH:+:$NODE_PATH}"
MINDFS_USAGE_303=1 GOPROXY=off go test ./server/internal/mindfs -count=1 -run '^TestProjectRouterUsage$' -v |
node -e '
const enc = require("js-tiktoken").getEncoding("o200k_base")
const n = s => enc.encode(s).length
const rows = {full: [], delta: [], ref: [], shared: []}
for (const line of require("fs").readFileSync(0,"utf8").split("\n")) {
  const m = line.match(/usage303 (full|delta|ref|shared) (\d+) (\{.*\})$/)
  if (!m) { console.log(line); continue }
  const {Prompt, Reads} = JSON.parse(m[3])
  const p = n(Prompt), r = Reads.reduce((a,s) => a+n(s),0)
  rows[m[1]].push([p,r,p+r,Reads.length,Buffer.byteLength(Prompt+Reads.join(""))])
}
for (const [mode, a] of Object.entries(rows)) {
  if (a.length !== 8) throw Error(mode)
  console.log(mode, a, a.reduce((x,y)=>x.map((v,i)=>v+y[i])))
}'
```

本次专项及关联测试均通过。四组提示词和工具返回的总字节依次为 74,871、47,886、46,661、46,472。交付文件为 `server/internal/mindfs/project_router_usage_test.go` 和 `docs/analysis/project-router-usage.md`。可用 `git log -1 --format=%H -- docs/analysis/project-router-usage.md` 核对报告版本。
