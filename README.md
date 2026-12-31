# MindFS

[English](./README.md) | [简体中文](./README.zh.md) | [Releases](https://github.com/ChanceAroundYou/mindfs/releases)

> **AI Agent Remote Access Gateway · Result Visualization**

Access your personal AI agents and workstation data anywhere, anytime through MindFS.

---

## Android app

MindFS ships an Android shell (Capacitor) that wraps the web UI and auto-updates from GitHub releases.

- Latest APK: https://github.com/ChanceAroundYou/mindfs/releases/latest
- Auto-update manifest: https://github.com/ChanceAroundYou/mindfs/releases/latest/download/android-version.json

The in-app updater checks the manifest above on launch (configurable via `VITE_ANDROID_VERSION_URL`).

---

## Screenshots

<p align="center">
  <img src="docs/images/mindfs-desktop.webp" alt="MindFS desktop UI" width="92%" />
</p>
<p align="center">
  <img src="docs/images/mindfs-mobile.webp" alt="MindFS mobile UI" width="92%" />
</p>

---

## Features

### Agent Sessions

- **Multi-Agent support**: Claude Code · OpenAI Codex · Antigravity · Grok · Cursor · GitHub Copilot · CodeBuddy · Cline · Augment · Kimi · Kiro · Qwen · Qoder · OMP · Pi · Hermes · DeepSeek Harness (DSH) · Reasonix · OpenCode · OpenClaw — installed agents are detected automatically.
- **Real-time streaming**: Token-by-token output pushed to the browser; tool calls, thought traces, permission prompts, and remaining context-window capacity are rendered live as structured, collapsible cards.
- **Flexible switching**: Switch agents or models mid-session from the composer; each agent keeps its own underlying CLI session.
- **Session search**: Search by session title or conversation content, then jump straight to the matched session and snippet.
- **External session import & sync**: Browse existing sessions from supported agent CLIs, import one into MindFS, and continue it as a native MindFS session. MindFS sessions can also be resumed in the agent CLI, and sync runs in both directions.
- **Binding persistence and recovery**: MindFS persists the mapping between its internal session and the underlying agent session, so the link can be restored after service restarts and follow-up messages continue on the same agent session when available.
- **Rich media input**: Attach files and images directly in your messages.
- **Multi-device sync**: Access the same instance from multiple devices simultaneously with live session sync.
- **Configuration Management & Switching**: Agents configurations / API providers can be backup / added and switched with one click, making it easier to move between multiple accounts or API keys.
- **Subagents**: Codex/claudecode subagents are automatically discovered and displayed.
- **Session fork**: Fork a session from any historical reply.
- **Scheduled tasks**: Trigger agents to run tasks at specified times.
- **Codex Remote Login**: Login to Codex remotely via the /login command.
- **Token Usage data**: Record and display token usage and context-window usage.

### Task Board

- **Task Orchestration**: Tasks capture work goals, progress, questions, history, and deliverables. Ordinary tasks default to one Worker; a Project Router coordinates project goals, follow-up, and delivery. [Project Router and task lifecycle](docs/project-router.md) · [task guide](docs/features/conversation-driven-tasks.md).
- **Concurrent Execution**: Run multiple tasks in parallel, with optional per-task worktree isolation.
- **Workflows**: Compose agent, human-approval and notification nodes in a visual editor, or let the agent draft one from a description. Publish project-wide, or globally with approval.
- **Deep Linking**: Dynamic, interactive associations between tasks, worktrees, sessions, and files.
- **Quick Creation**: Start a task from the board with file attachments, pasted images, and `@` file references.

### File Access

- **Multiple projects**: Manage several directories at once; sessions are organized per project and stay independent.
- **Self-hosted data**: Conversation history, file metadata, and view config are stored in the project's `.mindfs/` by default. The sidebar menu can place metadata for new projects under `~/.mindfs/<rootId>/`; an existing project-local `.mindfs/` is always reused.
- **File tree browser**: Full directory navigation with file preview; Markdown, images, and code all have dedicated renderers.

### Interaction

- **`/` slash commands**: Type `/` to trigger a command palette and quickly run preset operations.
- **`@` file references**: Type `@` to trigger path completion and attach any file as context for the agent.
- **`#` quick prompts**: Type `#` to trigger your saved prompt shortcuts inline.
- **Bidirectional file–session linking**: Jump from a file to the session that created it, or from a session to all files it touched.
- **Android, Browser app (PWA)**: Install to desktop or mobile home screen for a native-like experience — no app store required.
- **Mobile-optimized UI**: Bottom action bar within thumb reach, independent panel swipe navigation, input box adapts to the soft keyboard.
- **Notification Push**: Notifications are delivered via Web Push upon session status changes (iOS requires adding the page to the home screen).
- **User Habit Adaptation**: Support swapping the left and right sidebars, and switching between single-project and multi-project session lists.

### Access Modes

- **Local mode**: Accessible in the browser on the local machine immediately after startup — no account or configuration needed.
- **Private channel**: Use a private network (e.g. Tailscale) and access directly via `ip:port`.

### Plugin System

- **Custom views**: A plugin is a custom view for a file, following the pattern: receive file content → parse → render UI.
- **Agent-generated plugins**: Tell the agent "implement a txt novel reader" and it generates the plugin — all txt files are then displayed as a reading experience.
- **Interaction loop**: Plugins can register action buttons that send structured commands to the agent, completing the loop: customize plugin → browse file → agent interaction.

### Command Execution

- **Card output**: Command results are displayed as cards for clearer reading.
- **History suggestions**: Matching previous commands automatically appear as suggestions for quick input.
- **Screen-width adaptation**: Command output adapts to the screen width for a friendlier result view.
- **Selectable shell type**: Choose the shell used for command execution, so Windows users do not need to worry about shell type mismatches.
- **Session persistence**: Each session gets a long-lived shell, making tmux-like command continuity easier.

### Installation

- **Single Go binary**: The production build is one statically compiled binary that serves the web assets installed alongside it (`~/.local/share/mindfs/web/`).
- **Zero dependencies**: No Node.js, Docker, or daemon manager required on the host.
- **Cross-platform**: macOS (Intel + Apple Silicon), Linux (x86-64, ARM64, ARMv7), Windows (x86-64, ARM64).

---

## Quick Start

### Prerequisites

MindFS does not include any AI model — you need at least one Agent CLI installed locally. Choose what works for you:

| Agent | Install |
|-------|---------|
| **Claude Code** | https://code.claude.com/docs/en/quickstart |
| **OpenAI Codex** | https://developers.openai.com/codex/cli |
| **Antigravity** | https://antigravity.google/product/antigravity-cli (`agy acp`，首次使用先运行 `agy acp --login` 登录) |
| **Cursor** | https://cursor.com/cn/cli |
| **GitHub Copilot** | https://github.com/features/copilot/cli |
| **CodeBuddy** | https://www.codebuddy.ai/docs/cli/installation (`codebuddy --acp`) |
| **Cline** | https://cline.bot/kanban |
| **Augment** | https://www.augmentcode.com/product/CLI |
| **Kiro** | https://kiro.dev/cli/ |
| **OpenCode** | https://opencode.ai/ |
| **OpenClaw** | https://docs.openclaw.ai/ |
| **Kimi** | https://www.kimi.com/code/docs/kimi-cli/guides/getting-started.html |
| **Qwen** | https://qwen.ai/qwencode |
| **Qoder** | https://docs.qoder.com/cli/quick-start |
| **OMP** | https://github.com/can1357/oh-my-pi (`omp acp`) |
| **Pi** | https://github.com/badlogic/pi-mono/tree/main/packages/coding-agent, and the ACP adapter: https://github.com/svkozak/pi-acp |
| **Hermes** | https://hermes-agent.nousresearch.com/docs/user-guide/features/acp |
| **DeepSeek Harness (DSH)** | https://github.com/deepseek-ai/deepseek-harness, with the https://github.com/openma-ai/deepseek-harness-acp adapter |
| **Reasonix** | https://github.com/esengine/DeepSeek-Reasonix |
| **Grok Build** | https://x.ai/cli |

MindFS also collects commonly used agents in the local UI. Open the file-tree menu, choose **Agent Install & Update**, then use the generated install/update commands for your platform. The commands are launched in MindFS command mode so you can review and run them from the same workspace.

For DSH, the generated commands install the OpenMA ACP adapter into a dedicated `mindfs-acp` profile. Configure the provider, API key, and default model in `dsh web`; MindFS uses the same per-user `$DSH_HOME/settings.yaml` and `$DSH_HOME/.credentials.yaml`. The dedicated profile isolates the ACP composition only—it does not replace or hard-code the user's DSH Web configuration.

Once an agent is installed, start MindFS and interact with it through the browser.

### Install

**macOS / Linux**
```bash
curl -fsSL https://raw.githubusercontent.com/ChanceAroundYou/mindfs/main/scripts/install.sh | bash
```

Custom install path:
```bash
curl -fsSL https://raw.githubusercontent.com/ChanceAroundYou/mindfs/main/scripts/install.sh | bash -s -- --prefix your/path
```

**Windows (PowerShell)**
```powershell
irm https://raw.githubusercontent.com/ChanceAroundYou/mindfs/main/scripts/install.ps1 | iex
```

The install script auto-detects your OS and architecture, reads the latest version from the first line of [`release-notes.md`](https://raw.githubusercontent.com/ChanceAroundYou/mindfs/main/release-notes.md), then downloads the matching binary from [GitHub Releases](https://github.com/ChanceAroundYou/mindfs/releases). `release-notes.md` keeps release history with the newest entry at the top; `make release TAG=v1.2.3` commits and pushes it when changed, then uses only the top entry as the GitHub release notes.

### Uninstall

The uninstall command removes the installed binary, bundled web assets, bundled default `agents.json`, and the PATH entry added by the installer. User config and project `.mindfs/` data are kept by default.

**macOS / Linux**
```bash
installer="${TMPDIR:-/tmp}/mindfs-install.sh"
curl -fsSL https://raw.githubusercontent.com/ChanceAroundYou/mindfs/main/scripts/install.sh -o "$installer"
bash "$installer" --uninstall
```

**Windows (PowerShell)**
```powershell
$Installer = Join-Path $env:TEMP "mindfs-install.ps1"
Invoke-WebRequest -Uri "https://raw.githubusercontent.com/ChanceAroundYou/mindfs/main/scripts/install.ps1" -OutFile $Installer
& $Installer -Uninstall
```

To also remove user-level MindFS config and logs, add `--purge` on macOS/Linux or `-Purge` on Windows. Project `.mindfs/` directories are never removed automatically.

**Build from source** (requires Go 1.25+, Node.js 20+)
```bash
git clone https://github.com/ChanceAroundYou/mindfs.git
cd mindfs
make build      # output: ./mindfs
```

### Run

```bash
mindfs                        # manage current directory
mindfs /path/to/your/project  # manage a specific directory
mindfs -addr :9000 /path/to/your/project  # custom port
```

Open [http://localhost:7331/mindfs/](http://localhost:7331/mindfs/) in your browser. The default build serves under the `/mindfs` prefix; for a root deployment build with `MIND_FS_BASE=/ make build` and open `http://localhost:7331/`.

#### HTTPS (TLS)

Enable HTTPS with a self-signed certificate (auto-generated and reused across restarts):

```bash
mindfs -tls
mindfs -tls -addr :9000 /path/to/your/project
```

Open [https://localhost:7331/mindfs/](https://localhost:7331/mindfs/) in your browser. The auto-generated certificate includes SANs for `localhost`, `127.0.0.1`, `::1`, and all non-loopback, non-link-local unicast interface IPs, so LAN clients can connect without certificate name mismatches. Certificates are stored under the user config directory (e.g., `~/.config/mindfs/` on Linux).

Use custom certificate and key files:

```bash
mindfs -tls -cert /path/to/cert.pem -key /path/to/key.pem
```

MindFS automatically detects the availability of installed agents. This usually takes about one minute.

### Custom ACP Agents

MindFS can load an extra `agents.json` for agent CLIs that speak the ACP protocol. This is useful when you are testing a new agent or want to keep project-specific agent definitions outside the bundled defaults.

```json
{
  "agents": [
    {
      "name": "my-agent",
      "brief": "Short description shown in the install/update list.",
      "command": "my-agent",
      "protocol": "acp",
      "args": ["--acp"]
    }
  ]
}
```

Start MindFS with the extra config:

```bash
mindfs -agent-config /path/to/agents.json
```

The extra file can add new agents or override a bundled definition with the same `name`.

### CLI Reference

```bash
mindfs [flags] [root]
```

`root` is the directory to manage. If omitted, MindFS opens without adding a directory.

By default, `mindfs` starts or reuses a background service and opens the browser without registering automatic startup. Run `mindfs -autostart` once to enable it for the current user. Once enabled, normal terminal launches refresh a private snapshot of the visible environment and the existing startup entry. At automatic startup, MindFS restores that snapshot and then loads the recorded shell's rc/profile so newer shell values take precedence. Pass `-autostart=false` to remove the startup entry and environment snapshot.

MindFS uses a launch agent on macOS, a systemd user service on Linux, and the current user's startup registry entry on Windows. The environment snapshot can contain credentials and is stored under the platform user config directory (`os.UserConfigDir()/mindfs`) with user-only permissions.

#### Common Commands

```bash
mindfs
mindfs /path/to/project
mindfs -addr :9000 /path/to/project
mindfs -foreground /path/to/project
mindfs -status
mindfs -version
mindfs -update
mindfs -uninstall
mindfs -stop
mindfs -restart
mindfs -remove /path/to/project
mindfs -agent-config /path/to/agents.json
```

#### Flags

| Flag | Default | Description |
|------|---------|-------------|
| `-addr string` | `127.0.0.1:7331` | Listen address. Use `:7331` or `0.0.0.0:7331` to allow LAN access. |
| `-foreground` | `false` | Run the server in the foreground instead of starting a background service. |
| `-autostart` | `false` | Register or refresh automatic startup and the environment snapshot. Pass `-autostart=false` to disable an existing entry. |
| `-status` | `false` | Show background service status, PID, URL, and log file path. |
| `-version` | `false` | Show the current MindFS version. |
| `-update` | `false` | Check for and install the latest MindFS release. Restart MindFS manually after updating. |
| `-uninstall` | `false` | Print the uninstall command for the current platform. |
| `-stop` | `false` | Stop the background service for the selected address. |
| `-restart` | `false` | Stop the background service if present, then start it again. |
| `-remove` | `false` | Remove `root` from the managed directory list. If the server is running, it is removed through the local API; otherwise it is removed from the local registry. |
| `-config string` | resolved profile config (see below) | Read startup options from a JSON file. Explicit command-line flags override file values. See [`config.json`](./config.json) for a template. |
| `-agent-config string` | empty | Load one extra `agents.json` file. |
| `-web-push` | `true` | Enable PWA Web Push notifications. VAPID keys are generated automatically on first start. |
| `-notify-script string` | empty | Executable script for notification events. MindFS passes the JSON payload on stdin. |
| `-tls` | `false` | Enable HTTPS. If `-cert` and `-key` are not provided, MindFS generates and reuses a local self-signed certificate. |
| `-cert string` | empty | TLS certificate file in PEM format. Used with `-tls`; auto-generated when empty. |
| `-key string` | empty | TLS private key file in PEM format. Used with `-tls`; auto-generated when empty. |

Without `-config`, the config file is resolved by `internal/profile.Store.Resolve` in this order: explicit path → the `active-profile` pointer → the legacy `<config-dir>/config.json` (migrated into the `default` profile) → `<config-dir>/profiles/default/config.json` (the file need not exist).

#### Validated Dispatch

`mindfs dispatch <harness> <model> <prompt>` runs one prompt on exactly one harness with an explicit model. The command is fail-closed: argument count, harness lookup, model allowlist, executable/endpoint probes and credential presence are checked before any child process or MindFS session exists. A missing model can never fall through to a harness default.

```bash
mindfs dispatch claude claude-sonnet-5 "summarize this diff"
printf 'summarize this diff' | mindfs dispatch codex gpt-6.2-sol -
mindfs dispatch --root mindfs mindfs haiku "list open tasks"
```

`<prompt>` is literal text, or `-` to read stdin (bounded to 8 MiB). Flags: `--receipt <path>` writes the same JSON receipt to a file; `--timeout <duration>` caps the dispatch (default `10m`, minimum `1s`). Global flags `--root`, `--addr` and `--caller-token` are shared with the rest of the Meta-Harness CLI, and `--root` selects the MindFS project root for the `mindfs` harness.

Every attempt that reaches execution prints one JSON receipt on stdout with the harness, requested model, child-reported model and its source, child session/agent id, adapter version, probe/catalog evidence, invocation, timestamps, exit code and prompt SHA-256. The same entry is exposed to MCP clients as the `dispatch` tool (`harness`, `model`, `prompt`, optional `root_id` / `timeout` / `node`): without `node` it runs on the node hosting the MCP server, reuses the identical fail-closed pipeline, and returns the receipt JSON as the tool result. A non-zero `exit_code` is reported inside the receipt; usage errors surface as tool errors.

#### Cross-node dispatch

`mindfs dispatch --node <name> <harness> <model> <prompt>` runs the same validated dispatch on another node. Every path goes through a node daemon's gateway (`/local/api/agent/dispatch`), never directly to the target, so the daemon owns the node table and the link token. `--node` absent or `local` simply targets the local node — **it does not bypass the daemon**: harness execution lives in the daemon's Turn engine (`cli/cmd/agent_cli_dispatch.go:18-20`), so a running daemon is required either way.

The target owns preflight, credentials and the receipt. It runs an asynchronous job (`POST /api/dispatch/jobs`, polled with `GET /api/dispatch/jobs/{id}?wait=20s`); the origin only adds `executed_on`, `origin_node`, `transport` and `job_id`. The target verdict (exit `0`–`6`) is returned verbatim. Two origin-only codes describe the trip: `7` `node_unreachable` and `8` `node_incompatible`; there is no silent fallback to local.

The execution surface is closed by default. Set `dispatch.remote.enabled=true` in the target's `config.json` to expose it; with `dispatch.remote.node_token_file` it requires that shared token in `X-MindFS-Node-Token`, and without a token it accepts only direct loopback callers, never relayed requests. Tokens are read from the file only — never logged or echoed into receipts. See [docs/dispatch/cross-node-design.md](./docs/dispatch/cross-node-design.md) for the full contract and what remains for schemes D and H1/H2.

| Exit | Meaning |
|------|---------|
| `0` | Dispatch succeeded and the child reported the requested model |
| `1` | Dispatch failed (child error, non-zero exit, timeout, MindFS turn failure) |
| `2` | Usage error: wrong number of positional arguments or malformed flags; nothing was started |
| `3` | Unknown harness |
| `4` | Model is empty, implicit (`default`/`auto`), a wildcard, outside the harness manifest, or absent from the live catalog |
| `5` | Preflight probe failed: harness binary/endpoint, health check, or provider credentials missing |
| `6` | The harness itself did not honor the explicit model selector (`model_mismatch: true`); never reported as success. A gateway alias is recorded, not a failure |
| `7` | Cross-node only: the target node was unreachable, or the poll deadline expired; the target may still be running |
| `8` | Cross-node only: the target does not expose dispatch, rejected the link token, or returned an unusable response |

| Harness | Execution surface | Live catalog | Selector acknowledgment | Reported model |
|---------|-------------------|--------------|-------------------------|----------------|
| `claude` | in-process Turn engine → Claude agent SDK session (no hand-built CLI argv; the SDK spawns the CLI itself and deliberately omits `-p`) | `prober:agent:claude` + `prober:agent:claude.models` | init event `system.init.model` | assistant `message.model`, fallback `result.modelUsage` |
| `codex` | in-process Turn engine → `codex-sdk` app-server JSON-RPC (`codex app-server`, not `codex exec`) | `prober:agent:codex` + `prober:agent:codex.models` (app-server RPC) | rollout `payload.base_instructions.provenance.model` | stream `event.model`, fallback the rollout model |
| `mindfs` | in-process Turn engine → session API (`POST /api/sessions` with `agent`, `model`, `root_id`, then message + turn wait) | `prober:agent:mindfs` + `prober:agent:mindfs.models` | session detail `model` | session detail `model` |

There is no per-harness argv adapter on the dispatch path: `dispatch.TurnAdapter` runs each harness through the in-process session engine (`internal/dispatch/adapter_turn.go:8-11`), and the receipt records `invocation` as `turn://<harness>/<child-session-id>` (`adapter_turn.go:66-70`). The preflight probes are `CapabilitiesProbe = "prober:agent:<agent>"` and `CatalogProbe = "prober:agent:<agent>.models"` (`server/app/turn_runner.go:60-62`); no `claude --help` or `codex debug models` invocation exists in Go source.

Success means the harness received and acknowledged the explicit selector. The receipt records the session/turn that carried the model and the harness's own acknowledgment as `selected_model`; a different acknowledgment exits `6`. The downstream provider model is recorded separately as `reported_model`. When it differs from the selected model — for example a gateway rewrote the `haiku` alias to another provider's model — the receipt sets `gateway_alias: true` and still exits `0`: the downstream route is the user's configuration, not a selector failure.

The model allowlist lives in `internal/dispatch/manifest.go`. Claude uses aliases (`fable`, `opus`, `sonnet`, `haiku`) plus full IDs; the `[1m]` long-context suffix is accepted for Claude-backed entries. Codex uses the slugs the agent's model list reports. The `mindfs` harness unions both and picks the underlying agent from the model entry. For `mindfs`, the acknowledgment is the session's own `model` field — the model the harness applied — not the underlying agent's provider model; the receipt records the underlying agent so the two layers stay distinguishable.

Adding a model: add it to the manifest and, for codex or mindfs, confirm it appears in that agent's live catalog. Adding a harness: implement `dispatch.Adapter` (preflight must not start the harness) and register it in the `Registry map[string]Adapter` field of `dispatch.Options` (`internal/dispatch/dispatch.go:46` — it is a field, not a `Registry()` function), then document the execution surface, acknowledgment and reported-model sources here.

The ACP evaluation and its decision are in [docs/archive/analysis/dispatch-acp-decision.md](./docs/archive/analysis/dispatch-acp-decision.md).

---

## Contributing

Pull requests are welcome. For larger changes, please open an issue first to discuss the approach.

## License

[AGPL v3](LICENSE)

