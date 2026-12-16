# Dispatch: ACP evaluation and decision

> **决策段已被实现取代**：最终落地既不是 ACP 也不是 per-harness 原生 argv 适配器，而是
> **in-process session engine** —— `internal/dispatch/adapter_turn.go` 的 `TurnAdapter` 明写
> harness 通过进程内会话引擎执行，而非自己的 argv/HTTP client；注册表按 harness 键
> （`claude|codex|mindfs`，`internal/dispatch/dispatch.go:22,46`）。全仓无 `claude-agent-acp` /
> `codex-acp` 引用；ACP 只作内部用途（`server/internal/agent/acp/process.go`），与本文
> 「ACP remains internal」一句相符。三参数 CLI 契约与退出码 0–6 未变，本文的评估证据仍可引用。

Scope: decide whether `mindfs dispatch <harness> <model> <prompt>` should be built on
the Agent Client Protocol (ACP) or on per-harness native adapters. The three-argument
CLI contract is unchanged either way.

## Question

Can an ACP client launch Claude Code, Codex and MindFS, and select an explicit model
for each, reliably enough for a fail-closed one-shot dispatch?

## Evidence

The protocol defines model selection as a session config option:

- <https://github.com/agentclientprotocol/agent-client-protocol> —
  `agent-client-protocol-schema/src/v1/agent.rs` (`session/set_config_option`,
  lines 1266, 1488, 1727, 1976; `SetSessionConfigOptionRequest` at 2563).
- MindFS already consumes this method as an ACP **client**:
  `server/internal/agent/acp/process_model_mode.go:120` calls
  `conn.SetSessionConfigOption(...)`; the SDK is
  `github.com/coder/acp-go-sdk v0.13.5` (`go.mod:7`, replaced by a fork at `go.mod:48`).

Claude Code has an ACP server adapter:

- <https://github.com/agentclientprotocol/claude-agent-acp> —
  `src/session-model.ts` defines `MODEL_CONFIG_ID = "model"` (line 16);
  `src/session-config-options.ts` builds the `model` select and validates
  `session/set_config_option` for it (line 261, validation at 288);
  `docs/model-configuration.md` documents the model option.

Codex has an ACP server adapter:

- <https://github.com/agentclientprotocol/codex-acp> —
  `src/ModelConfigOption.ts` builds the model options;
  `src/SessionConfigOptions.ts` wires them into session config.

Both repositories were confirmed with `gh repo view` (Claude's repository redirects
from `zed-industries/claude-code-acp` to `agentclientprotocol/claude-agent-acp`).

What is present on this node:

```text
$ command -v claude codex mindfs
/home/xiaokubao/.local/bin/claude
/home/xiaokubao/.local/bin/codex
/home/xiaokubao/.local/bin/mindfs

$ command -v claude-agent-acp codex-acp
(no output)
```

The two ACP adapter binaries are not installed. MindFS itself exposes HTTP and is an
ACP client, not an ACP server: there is no endpoint an external ACP client could use
to drive the `mindfs` harness.

The native CLIs do expose the selector acknowledgment and the downstream model the
contract needs:

```text
$ claude --help | grep -E -- "--model|-p, --print"
  --model <model>                       Model for the current session. Provide
  -p, --print                           Print response and exit (useful for

$ codex exec --help | grep -E -- "-m, --model"
  -m, --model <MODEL>

$ codex debug models
{"models":[{"slug":"gpt-6.2-sol", ...}]}
```

Claude's `stream-json` output reports `session_id`, the model the CLI accepted in the
init event (`system.init.model`), and the API model in `assistant.message.model`.
Codex's `exec --json` reports `thread_id`, and the rollout file records the `-m` value
in `payload.base_instructions.provenance.model`. The split between "what the harness
accepted" and "what the provider reported" is exactly what distinguishes a harness
that ignored the selector from a gateway that rewrote an alias.

## Decision

Use per-harness native adapters for the dispatch entry. ACP remains MindFS's internal
runtime protocol for agents it hosts; the dispatch entry does not add an ACP transport.

Reasons:

1. **Coverage.** ACP would cover Claude and Codex only through two extra Node adapter
   binaries that are not installed, and would not cover MindFS at all because MindFS
   has no ACP server. Three native adapters cover all three harnesses with no new
   runtime dependency.
2. **One-shot fit.** ACP is a bidirectional JSON-RPC session protocol: initialize,
   authenticate, create a session, enumerate config options, set the model, send a
   prompt, stream updates, cancel. The native CLIs already expose a non-interactive
   mode with an explicit model flag and machine-readable output.
3. **Selector evidence.** Success is defined as the harness receiving and
   acknowledging the explicit selector; the downstream provider model is recorded,
   not enforced. Native output carries that acknowledgment (Claude init model, Codex
   rollout provenance, MindFS session model) alongside the provider's reported model.
   An ACP client would see only the adapter's selected option, and would not separate
   a gateway alias from a selector failure.
4. **Versioning.** ACP adapter versions and native CLI versions move independently.
   Adding ACP would add a second version surface per harness and a second auth path,
   while the native path is already probed for `--version` and capabilities.

## Limits of this decision

- ACP model options are adapter-defined display IDs mapped to provider models; the
  mapping can change between adapter releases. The native adapters face the same
  mapping problem at the CLI/provider boundary, but the acknowledgment/reported split
  makes it visible and keeps a gateway rewrite out of the failure path.
- A future generic ACP harness adapter is a reasonable extension once
  `claude-agent-acp` / `codex-acp` are installed and a stable non-interactive
  handshake is available. It would be a fourth entry in the adapter registry, not a
  replacement for the three native adapters.
- The decision is based on the adapters and CLIs available on 2026-12-09; it does not
  claim that ACP cannot work, only that it adds cost without covering the `mindfs`
  harness.

## Reproducing the probes

```bash
gh repo view agentclientprotocol/claude-agent-acp --json url
gh repo view agentclientprotocol/codex-acp --json url
curl -sL https://raw.githubusercontent.com/agentclientprotocol/claude-agent-acp/main/src/session-model.ts | grep -n MODEL_CONFIG_ID
curl -sL https://raw.githubusercontent.com/agentclientprotocol/codex-acp/main/src/ModelConfigOption.ts | head
command -v claude-agent-acp codex-acp
claude --help | grep -E -- "--model|-p, --print"
codex exec --help | grep -E -- "-m, --model"
```