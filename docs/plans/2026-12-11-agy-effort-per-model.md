# agy 档位按模型自适应与不支持档位的自动映射

> Scope IDs: G-YL（claimed 2026-12-11T11:52Z）

状态：Active
日期：2026-12-11

## 现象

- antigravity（agy）harness 下，档位选择器对所有模型都列出同一组档位（含 `max`）。
  实际 agy 没有模型支持 `max`，`claude-opus-5-5` / `claude-sonnet-5-5` 连 `xhigh` 都不支持。
- 选到模型不支持的档位（如 opus + `xhigh`/`max`）时，agy 以 JSON-RPC `-32602`
  「Thinking level ... is not offered for model ...」拒绝；打开会话时带这类已保存/API
  传入的档位会让整次开会话失败。
- 运行中改档位在 ACP 会话上被静默丢弃：effort 变化走 `sessionReuse` 分支，而该分支只
  应用 model/mode/plan，没有应用 thought_level。

## 事实（来自 agy ACP 探测）

`session/new` 与 `session/set_config_option(model)` 的返回里，`models.availableModels`
是按档位展开的变体 id（`claude-opus-5-5-high`），而 `configOptions[category=model]`
只有基名；`thought_level` 选项的取值就是当前模型支持的档位，越界即 `-32602`。

| 模型 | 支持档位 |
|---|---|
| gemini-4-neon | low, medium, high, xhigh |
| gemini-4-carbon | low, medium, high |
| gemini-4-hydrogen | low, medium, high, xhigh |
| claude-opus-5-5 | low, medium, high |
| claude-sonnet-5-5 | low, medium, high |
| gemini-pro-orchestrator(-neon/-argon) | 无（无 thought_level 选项） |

## 改动

- `server/internal/agent/acp/config_options.go`：由 tier-suffixed `availableModels`
  归纳 `基模型 → 档位集合`，为每个模型填 `Efforts`/`SupportEffort`；没有任何变体的基名
  判为不支持档位。新增 `resolveThoughtLevel`：请求档位不在当前可取集合时映射到最高档。
- `server/internal/agent/acp/session.go`：`ListModels` 传入归纳结果；新增 `SetThoughtLevel`
  方法供运行期原地改档位。
- `server/internal/agent/acp/process_model_mode.go`：`SetThoughtLevel` 发送前先
  `resolveThoughtLevel`，不再把不支持档位原样发给 agent。
- `server/internal/api/usecase/session_agent_open.go`：`sessionReuse` 分支在 model 之后
  尽力应用 thought_level（仅对实现了 `SetThoughtLevel` 的会话，即 ACP）；失败只上报，
  不回滚整次请求。

## 验证

- 定向 Go 测试：`server/internal/agent/acp/config_options_tiers_test.go`。
- 受影响的包：`go test ./server/internal/agent/acp/ ./server/internal/agent/ ./server/internal/api/usecase/`。
- 实盘来自对 agy ACP 的隔离探测（未改生产实例）。