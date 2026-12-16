# 回合边界的内容判据：非人类来源 result 按收尾正文收口

> Scope IDs: G-XR（claimed 2026-12-10T13:35Z）

## 背景

G-KG 的判据是**白名单**：只有 `Origin == nil` 或 `Origin.Kind == "human"` 的 ResultMessage
算回合边界。2026-12-10 pc-wsl 会话 `1795153550-b2ba5c5c4723`（llm-deploy / local llm）
暴露了它的盲区：

- 18:56:42 用户发「继续处理！」。此刻 CLI 正在压缩 / 续跑（`system/status: "compacting"`）。
- 转录 `10:56:42.575Z queue-operation enqueue` → `10:57:30.112Z queue-operation remove
  reason="absorbed_mid_turn"`：消息**没有新开 generation**，被折叠进正在跑的那一次，
  渲染成 `<system-reminder>`「The user sent a new message while you were working」。
- 19:23:43 该 generation 收尾，`result` 带 `origin.kind=task-notification`、
  `subtype=success`、`result_len=1538` —— 与转录里助手收尾回答的 856 个汉字**逐字节相同**。
  白名单拒收 ⇒ waiter 永不收口 ⇒ pending 灯常亮。
- 19:55:29 30 分钟空闲看门狗兜底（`idle=30m14s`）才收口。**任务 19:23:43 就停了，
  显示亮了 31 分 46 秒。**

当天该会话 `result.ignored origin=task-notification` 26 条，另两个出过「停不掉」的会话
各 4 / 3 条，其余会话 0 条 —— 挂起与 ignored 完全同相关。

## 根因：origin 不是「这条 result 属于谁」

从 CLI bundle（2.1.283）读出两处硬证据：

```js
function dut(e){ return e.origin ?? (e.commandMode==="task-notification" ? bA : void 0) }
// bA = Object.freeze({kind:"task-notification"})
```

```js
let Bt={ ..., origin:A.origin, ... }        // result 抄驱动这次 generation 的命令
Y5({startedAt, common:{...Bt}, variant:{...}})   // → {type:"result", ...}
```

**result 的 origin 抄的是「哪条命令 drove 了这次 generation」**，不是「这条 result 属于谁」。
`commandMode==="task-notification"` 的入队命令一律被 `dut()` 打上 task-notification。

该会话全生命周期：`<task-notification>` 入队 1016 条、`queued_command` mode=task-notification
377 条 vs mode=prompt 130 条、`absorbed_mid_turn` 580 条、`compact_boundary` 106 条 ——
**74% 的入队命令是后台任务通知**。普通会话「发一条 → 等一个 result」，result 必带人类
origin；这条会话的回合几乎全由后台任务自驱，人类消息被吸收进这些 generation，收尾 result
因此继承 task-notification origin。

所以 **origin 回答的是「谁喂了这次 generation」，不是「用户这一轮结束了没有」**。人类发起
的回合完全可以以 task-notification origin 收尾。

## 修复（本次只做这一条）

**判据 A（内容比对）**：非人类来源的 result，若其正文与**本轮已流出的助手正文尾部**
逐字节一致，它就是这一轮的终结 result，按边界收口。

- 新增回合级正文尾部缓存 `turnTextTail`：在 `emitMessageChunkWithMeta` 里累积主回合正文
  （子代理正文走独立卡片，不进比对尾），上界 `turnTextTailLimit`（64KiB）。
- 清尾两处：新回合开始（`SendMessage`）与回合收口（`completeTurn`）。带上一轮的尾进新回合
  会让上一轮的收尾 result 在新回合开头被误认成边界（幽灵回合）。
- 比对只在「正文确实已流出且逐字对得上」时收口。**判据失效时退回现状**（继续等），
  不会比修之前更差 —— 这是本判据相对「静默 N 分钟」的关键优势。
- 不回退 G-KG：正文对不上的通知 result 仍被忽略；取消已武装的路径（G-XD/G-XL）不变。

为什么不用「静默 N 分钟」：常数选不好会误杀长工具调用；而内容比对不依赖时间常数，也不依赖
origin 枚举的完整性。

## 不做

- 不改 `isTurnBoundaryResult` 的白名单本体 —— 它仍是第一判据，内容判据只补它的盲区。
- 不动 codex/acp/antigravity 的收口路径（本缺陷是 claude 特有：origin 白名单 + 本地 waiter）。
- 不缩短 30 分钟空闲看门狗（`sessionTurnIdleTimeout`）—— 它仍是最后一道兜底。
- 不改 WS 帧、前端、`staleCancelTarget` 闸门。

## 验收

- 定向测试（`session_result_boundary_content_test.go`）：
  - 命中收口：本轮已流出收尾正文 + task-notification result 正文一致 ⇒ 收口 + MessageDone。
  - 不命中继续等：派发型短通知正文 ≠ 本轮正文 ⇒ 不收口（钉住 G-KG 幽灵回合不回退）。
  - 子代理正文不进比对尾；空正文永不命中；收口即清尾。
  - 尾部有界且仍能比对收尾正文。
- 变异验证：把 `matchesResultText` 改成恒 false → 命中用例红；改成恒 true → 三个「不该收口」
  用例红。
- 回归：G-KG 的 `TestResultOriginNonBoundaryIsIgnored`、G-XD 的
  `TestCancelArmsBeforeInterruptACKRace`、G-XL 的 `TestCancelStalledTurnConvergesWithoutResult`
  保持绿。
- `make check-upstream` 绿。