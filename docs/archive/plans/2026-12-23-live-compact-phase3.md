# Live Compact 第三期：首次转发归档精简、稳定回读与账本

> Scope IDs: G-WTU（claimed 2026-12-23T05:06Z）

状态：已完成（本地提交；未 push、未部署、未重启、未修改线上配置）。

## 目标与边界

在第二期历史折叠选择之上，对最新闭合轮次的确定性安全工具输出做**首次转发精简**：先完整归档原文，再把转发体替换为可回读的精简指针，减少冗余内容进入上游缓存；同一会话后续请求复用同一表示，不重复精简。

硬性边界：

- 不做模型识别、定价表、阶梯计价、按模型分支或剩余寿命预测。
- 不改变普通热缓存、冷缓存、紧急窗口、sticky 与第二期组合选择规则；首次精简账本与历史 `Folded*`/`New*` 字段分开。
- 仅处理确定性安全类型和阈值；源码、数学证明、科研数据、用户明确要求完整内容、识别不确定或已含指针的内容保留原文。
- 首次精简必须先成功归档完整原文；归档失败、未变短或解码失败时逐块保留原文，下一请求不会收到指向不存在文件的指针；失败及回退原因进入账本。
- 回读只允许读取当前会话/上下文拥有的归档，禁止跨会话、跨对话或跨根路径；回读日志只记录次数、范围、返回字节与失败原因，不记录原文或密钥。
- 预览不写归档、日志或会话状态。

## 实现要点

- **分类与阈值**：`ClassifyFirstForward` 识别重复日志、测试/编译输出、超大结构化 JSON、重复 grep/目录列表；保留用户完整请求、源码、数学证明、科研数据与不确定内容。配置新增三态 `FirstForward`（nil=开启）、`FirstForwardMinBytes`（默认 4096）与 `FirstForwardMinSavings`（默认 1024）。
- **首次精简流程**：`firstForwardPass` 只对最新闭合轮次的 tool result 分类；先 `ArchiveStore.Write` 写入完整原文，再经适配器 `Encode(RenderPointer(...FirstForward))` 渲染精简卡，校验确实变短且达到最小节省后进入 splice + verify；替换在验证通过后才提交状态与 JSONL 记录。每会话 `FirstForwardState` 记录 key→归档名/指针字面量，重启时从 `first-forward` JSONL 恢复并校验归档文件（普通文件、非符号链接、大小匹配）；归档缺失时用原文修复后再复用。
- **稳定指针**：首次精简卡片包含类别、原始字节/token、行数、归档绝对路径、摘录及回读提示（Read offset/limit、shell `sed`、`GET /context/read`）；历史折叠卡片逐字节不变。Antigravity 同 token 多会话时回读 URL 附带 `conversation_id`。
- **回读端点**：`/p/{token}/context/read` 与 `/c/{provider}/.../context/read` 支持 `archive`、`offset`、`limit`（`limit=0` 读全文）；严格校验 24 位小写 hex 归档名与普通文件，校验会话 `foldAllowed` 及归档归属（历史 commits + 首次精简受保护文件名）；错误返回明确状态与原因，所有尝试计数与原因持久化到 `first-forward-reads` JSONL 并通过账本 `first_forward.read_backs` 累计。
- **账本**：`LedgerEntry.FirstForward` 记录 `blocks/new_blocks/reused_blocks/kept_blocks`、原始字节、首次转发字节、精简字节、归档尝试/成功/失败、类别、回退原因、回读统计；与历史折叠字段独立。
- **适配器**：Anthropic Messages、Responses 与 Antigravity Chat 解析最新用户文本（排除 tool result 内部文本）以识别用户完整内容要求；归档/指针编码/切片复用现有适配器能力。

## 测试与验证

- `go test ./server/internal/agent/fold/... ./server/internal/agent/proxy/ -count=1`：覆盖分类（安全类型、源码/证明/科研/中英文用户完整请求、不确定、已折叠）、归档失败逐块保留、未变短回退、预览零写入、重复请求复用、重启恢复、已精简请求不重复处理、归档缺失修复、ReadRange 校验与符号链接拒绝、回读统计持久化、扫描保护、三适配器扫描与用户文本、回读归属隔离（跨会话/跨对话/observe-only/非法查询）、Responses provider/thread 路径、账本字段与离线回放。
- `TestFirstForwardOfflineReplayComparison`（本地 `httptest` 上游完全离线模拟，非生产观测）：7 个固定夹具，对比完整原文路径与第三期首次/复用请求字节、回读次数、处理耗时和错误率；输出明确标注 `boundary=local_simulation_only`，字节数为精确线体字节，耗时仅为本地进程单次测量，不代表真实缓存/计费/网络延迟。
- 其余门禁：`go test ./server/internal/agent/...`、`make check-upstream`、`go test ./...`（按仓库门禁执行）。

## 离线回放样本（一次本地运行，耗时随机器变化）

| 夹具 | 完整原文字节 | 首次转发字节 | 后续复用字节 | 回读次数 | 错误 |
|---|---:|---:|---:|---:|---:|
| repeated_log | 11333 | 1932 | 1932 | 1 | 0 |
| large_json | 10809 | 2865 | 2865 | 1 | 0 |
| test_build_output | 5500 | 2313 | 2313 | 1 | 0 |
| repeated_listing | 6590 | 1425 | 1425 | 1 | 0 |
| source_code | 6186 | 6186 | 6186 | 0 | 0 |
| math_proof | 5433 | 5433 | 5433 | 0 | 0 |
| user_full_request | 11342 | 11342 | 11342 | 0 | 0 |

错误率 0/21 = 0.0000。保留类夹具与完整路径字节一致并免除归档/回读。

## 已知限制

- 分类基于确定性词法/结构启发式；不确定内容一律保留原文，因此非列表型重复文本、复杂日志或未知结构化输出不会被精简。
- 回读端点要求客户端提供归档基名与会话令牌/线程/对话标识；不新增跨节点或跨会话代理读取能力。
- 首次精简只作用于最新闭合轮次；历史轮次继续由第二期历史折叠规则处理。
- 离线回放只验证线体字节与本地处理路径，不测量真实 LLM 缓存命中、成本或线上延迟。