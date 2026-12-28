package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"strings"
	"time"

	"mindfs/server/internal/agent/acp"
	"mindfs/server/internal/agent/claude"
	"mindfs/server/internal/agent/codex"
	"mindfs/server/internal/agent/fold"
	"mindfs/server/internal/agent/proxy"
	agenttypes "mindfs/server/internal/agent/types"
)

// compactProxyBinding 是把一个 CLI 会话绑到 compact-strip 代理上所需的全部改动。
//
// settingsJSON 不是可选项：Claude Code 会把 `~/.claude/settings.json` 的 env
// 应用到进程环境之上，SDK 传下去的 ANTHROPIC_BASE_URL 会被它盖回上游地址
// （实测：进程环境指向不可达端口，CLI 依旧走 settings 的地址并成功回包）。
// 只有优先级更高的 `--settings` 能让 CLI 真正走代理。
type compactProxyBinding struct {
	env          map[string]string
	settingsJSON string
}

// compactProxyEnv builds the extra env vars that route this session through the
// compact-strip proxy.  Returns nil if the proxy is not running or the upstream
// base URL cannot be resolved (a session we cannot forward is worse than no
// proxy at all: it would fail every request).
// Also records the token in pendingProxyTokens so GetOrCreate can attach it to
// the sessionEntry for cleanup on close.
func (p *Pool) compactProxyEnv(sessionKey string, def Definition, configDir string) *compactProxyBinding {
	return p.compactProxyAccess(sessionKey, def, configDir, strings.TrimSpace(configDir) == "", nil)
}

func (p *Pool) compactProxyAccess(sessionKey string, def Definition, configDir string, mayRead bool, archive *fold.TurnArchive) *compactProxyBinding {
	if p.compactProxy == nil {
		return nil
	}
	realBaseURL := resolveClaudeUpstreamBaseURL(def.Env, configDir)
	if realBaseURL == "" {
		return nil
	}
	token := make([]byte, 8)
	if _, err := rand.Read(token); err != nil {
		return nil
	}
	tok := hex.EncodeToString(token)

	port := p.compactProxy.Port()
	// 隔离会话始终不能读用户归档。项目对话可以持有当轮独享的内存归档。
	if archive != nil {
		p.compactProxy.RegisterProjectTurn(tok, realBaseURL, sessionKey, "claude", archive)
	} else if mayRead {
		p.compactProxy.RegisterSessionWithKey(tok, realBaseURL, sessionKey)
	} else {
		p.compactProxy.RegisterSessionObserveOnly(tok, realBaseURL, sessionKey)
	}

	p.mu.Lock()
	p.pendingProxyTokens[sessionKey] = tok
	p.mu.Unlock()

	proxyURL := fmt.Sprintf("http://127.0.0.1:%d/p/%s", port, tok)
	settingsJSON, err := json.Marshal(map[string]any{
		"env": map[string]string{"ANTHROPIC_BASE_URL": proxyURL},
	})
	if err != nil {
		p.compactProxy.UnregisterSession(tok)
		p.mu.Lock()
		if p.pendingProxyTokens[sessionKey] == tok {
			delete(p.pendingProxyTokens, sessionKey)
		}
		p.mu.Unlock()
		return nil
	}
	log.Printf("[proxy] session bound token=%s upstream=%s", proxy.ShortToken(tok), clampUpstreamForLog(realBaseURL))

	return &compactProxyBinding{
		env: map[string]string{
			"ANTHROPIC_BASE_URL":        proxyURL,
			"MINDFS_PROXY_TOKEN":        tok,
			"MINDFS_COMPACT_SIGNAL_URL": fmt.Sprintf("http://127.0.0.1:%d/compact-signal", port),
		},
		settingsJSON: string(settingsJSON),
	}
}

// antigravityCompactProxyEnv points an Antigravity session at the live-compact
// proxy when the agent is already configured for gateway mode.
//
// `agy` switches its model traffic to OpenAI Chat Completions as soon as
// AGY_LLM_GATEWAY_URL is set, so that URL is the only interception point the CLI
// offers. The original URL becomes the proxy's upstream; without one there is
// no OpenAI-compatible backend to forward to, and the session keeps its normal
// OAuth path untouched.
func (p *Pool) antigravityCompactProxyEnv(agentName, sessionKey string, env map[string]string, observeOnly bool) map[string]string {
	if p.compactProxy == nil {
		return env
	}
	realBaseURL := strings.TrimSpace(env["AGY_LLM_GATEWAY_URL"])
	if realBaseURL == "" {
		return env
	}
	// A gateway HTTP proxy would have to be applied by MindFS's own outbound
	// transport; forwarding the absolute-form requests `agy` sends to a local
	// proxy through a second proxy is not supported. Leave the session alone
	// rather than break a working enterprise setup.
	if strings.TrimSpace(env["AGY_LLM_GATEWAY_PROXY_URL"]) != "" {
		log.Printf("[agent/pool] antigravity.live_compact.skip reason=gateway_proxy_url_set")
		return env
	}
	u, err := url.Parse(realBaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		log.Printf("[agent/pool] antigravity.live_compact.skip reason=bad_gateway_url")
		return env
	}
	// `agy acp` keeps one process per configured agent and reads its gateway
	// URL once, at start. Every session on a live process therefore reuses the
	// token that URL carries; folding is attributed per conversation from the
	// request body, so a second conversation does not have to give up its fold
	// state.
	if p.antigravityProcessRunning(agentName) {
		p.mu.Lock()
		binding := p.antigravityProxyBindings[agentName]
		if binding != "" {
			p.pendingProxyTokens[sessionKey] = binding
		}
		p.mu.Unlock()
		if binding == "" {
			log.Printf("[agent/pool] antigravity.live_compact.skip reason=existing_process_without_binding")
			return env
		}
		return env
	}

	token := make([]byte, 8)
	if _, err := rand.Read(token); err != nil {
		return env
	}
	tok := hex.EncodeToString(token)

	// A process that is gone leaves its token unregistered by its session's
	// close; drop any stale binding before publishing the new one.
	p.mu.Lock()
	stale := p.antigravityProxyBindings[agentName]
	if p.antigravityProxyBindings == nil {
		p.antigravityProxyBindings = make(map[string]string)
	}
	p.antigravityProxyBindings[agentName] = tok
	p.pendingProxyTokens[sessionKey] = tok
	p.mu.Unlock()
	if stale != "" {
		p.compactProxy.UnregisterSession(stale)
	}

	p.compactProxy.RegisterSessionWithHarness(tok, realBaseURL, sessionKey, "antigravity", !observeOnly)

	out := cloneEnv(env)
	out["AGY_LLM_GATEWAY_URL"] = fmt.Sprintf("http://127.0.0.1:%d/p/%s", p.compactProxy.Port(), tok)
	out["AGY_LLM_GATEWAY_WIRE_PROTOCOL"] = "openai"
	log.Printf("[proxy] session bound token=%s harness=antigravity upstream=%s", proxy.ShortToken(tok), clampUpstreamForLog(realBaseURL))
	return out
}

// antigravityProcessRunning reports whether the shared ACP process for this
// agent is alive. ACP refuses to apply Env to an existing process.
func (p *Pool) antigravityProcessRunning(agentName string) bool {
	if p.acp == nil {
		return false
	}
	_, ok := p.acp.ProcessIDs()[agentName]
	return ok
}

// cloneEnv 在空输入时返回 nil，直接写会 panic —— agent 定义没有 env 是常态
// （本机 claude 的 provider 配置就在 ~/.claude/settings.json），所以这里必须
// 自己建 map。症状是 probe 直接 `assignment to entry in nil map`。
func mergeCompactProxyEnv(base map[string]string, binding *compactProxyBinding) map[string]string {
	if binding == nil {
		return base
	}
	if base == nil {
		base = make(map[string]string, len(binding.env))
	}
	for k, v := range binding.env {
		base[k] = v
	}
	return base
}

// withClaudeProviderEnv 给「隔离 ConfigDir」的 Claude 会话补上用户 settings 里的
// provider 环境变量。
//
// Router / workflow 推荐器 / 结果转换器都跑在 <account>/router/claude 下，刻意
// 不读用户的 settings：用户 hooks、plugins、tool 权限不能漏进来。代价是 CLI 也
// 读不到 settings.env 里的 provider 凭据，于是落到官方登录并报
// "Not logged in · Please run /login" —— 表现为 Router 每轮失败、工作流自动选择
// 永远回退到第一个可用 workflow（按 id 排序即 workflow-blank / 「空白执行」）。
//
// 这里只继承 provider 相关的键（ANTHROPIC_* 与 Bedrock/Vertex 开关），hooks 与
// 进程级开关（BASH_ENV/OMC_SKIP_HOOKS/...）一律不继承。configDir 为空时是普通
// 会话，CLI 自己会读用户 settings，行为保持不变。显式 agent env 优先。
func withClaudeProviderEnv(env map[string]string, configDir string) map[string]string {
	if strings.TrimSpace(configDir) == "" {
		return env
	}
	userEnv := claude.ClaudeUserSettingsEnv()
	if len(userEnv) == 0 {
		return env
	}
	inherited := map[string]string{}
	for key, value := range userEnv {
		if !isClaudeProviderEnvKey(key) {
			continue
		}
		if _, ok := env[key]; ok {
			continue
		}
		inherited[key] = value
	}
	if len(inherited) == 0 {
		return env
	}
	merged := make(map[string]string, len(env)+len(inherited))
	for key, value := range env {
		merged[key] = value
	}
	for key, value := range inherited {
		merged[key] = value
	}
	return merged
}

func isClaudeProviderEnvKey(key string) bool {
	switch key {
	case "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX":
		return true
	}
	return strings.HasPrefix(key, "ANTHROPIC_")
}

// claudeSessionEnv 装配一个 Claude runtime 子进程的 env 与 --settings JSON。
//
// 窗口策略压在最外层：它只由这一次会话的模型名（是否带 [1m]）决定，不该被
// agent env 或用户 settings 里继承来的值改写（见 claude.WithLongContextPolicy）。
func (p *Pool) claudeSessionEnv(def Definition, in agenttypes.OpenSessionInput) (map[string]string, string) {
	env := withClaudeProviderEnv(cloneEnv(def.Env), in.ConfigDir)
	settingsJSON := ""
	if binding := p.compactProxyAccess(in.SessionKey, def, in.ConfigDir, compactMayRead(in), in.ProjectTurnArchive()); binding != nil {
		env = mergeCompactProxyEnv(env, binding)
		settingsJSON = binding.settingsJSON
	}
	return claude.WithLongContextPolicy(env, in.Model), settingsJSON
}

// SetManagedEnv records node-level env injected into every agent child process.
// The pool itself is process-wide (shared by accounts), so these are node facts,
// not per-account values.
func (p *Pool) SetManagedEnv(env map[string]string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.managedEnv = cloneEnv(env)
}

// runtimeChildEnv overlays the managed node env and, for Claude only, the
// legacy caller token. Codex and ACP may share processes. They must never
// receive caller credentials, including when running a dedicated SDK chat.
func (p *Pool) runtimeChildEnv(protocol Protocol, env map[string]string, callerToken string) map[string]string {
	p.mu.Lock()
	managed := cloneEnv(p.managedEnv)
	p.mu.Unlock()

	out := cloneEnv(env)
	if len(managed) > 0 {
		if out == nil {
			out = make(map[string]string, len(managed))
		}
		for key, value := range managed {
			out[key] = value
		}
	}
	if protocol == ProtocolClaudeSDK && strings.TrimSpace(callerToken) != "" {
		if out == nil {
			out = make(map[string]string, 1)
		}
		out["MINDFS_CALLER_TOKEN"] = callerToken
	}
	return out
}

func (p *Pool) openSession(ctx context.Context, protocol Protocol, def Definition, in agenttypes.OpenSessionInput, lease *agenttypes.WorkerLease) (agenttypes.Session, error) {
	return p.openBoundSession(ctx, protocol, def, in, lease, &sessionEntry{sessionKey: in.SessionKey})
}

func (p *Pool) openBoundSession(ctx context.Context, protocol Protocol, def Definition, in agenttypes.OpenSessionInput, lease *agenttypes.WorkerLease, owner *sessionEntry) (agenttypes.Session, error) {
	// 工具回合必须由能执行完整工具策略的适配器承接。
	if in.SessionChannel != "" && (lease != nil || in.CallerToken != "" || len(in.Tools) > 0 || in.ToolPolicy != nil || (protocol != ProtocolCodexSDK && protocol != ProtocolClaudeSDK && protocol != ProtocolACP)) {
		return nil, errors.New("session channel requires a dedicated ordinary SDK chat")
	}
	if protocol != ProtocolClaudeSDK && (len(in.Tools) > 0 || in.ToolPolicy != nil) {
		if protocol == ProtocolCodexSDK && lease == nil {
			return openCodexRouterWithCompact(def, in, p.compactProxy)
		}
		return nil, errors.New("router tools require an isolated Claude or Codex router session")
	}
	switch protocol {
	case ProtocolClaudeSDK:

		toolPolicy := in.ToolPolicy
		if lease != nil && lease.Duty() == agenttypes.WorkerDutyWrite {
			in.Tools, toolPolicy = lease.FileTools()
		} else if lease != nil {
			toolPolicy = agenttypes.WorkerReadOnlyToolPolicy()
		}
		in.ToolPolicy = toolPolicy
		env, settingsJSON := p.claudeSessionEnv(def, in)
		env = channelEnv(p.runtimeChildEnv(ProtocolClaudeSDK, env, in.CallerToken), in.SessionChannel)
		return p.openClaudeAdapter(ctx, claude.OpenOptions{
			AgentName:             in.AgentName,
			SessionKey:            in.SessionKey,
			Model:                 in.Model,
			Effort:                in.Effort,
			PlanMode:              in.PlanMode,
			RootPath:              in.RootPath,
			Command:               def.Command,
			Args:                  append([]string{}, def.Args...),
			Env:                   env,
			DeveloperInstructions: in.DeveloperInstructions,
			ResumeSessionID:       in.AgentSessionID,
			ForkSessionID:         in.ForkPoint.AgentSessionID,
			ResumeMessageID:       in.ForkPoint.ClaudeMessageUUID,
			ConfigDir:             in.ConfigDir,
			Tools:                 in.Tools,
			ToolPolicy:            toolPolicy,
			SettingsJSON:          settingsJSON,
			WorkerLease:           lease,
		})
	case ProtocolCodexSDK:
		var codexUserOrdinal *int
		if in.ForkPoint.Kind == agenttypes.ForkPointCodexUserOrdinal {
			value := in.ForkPoint.CodexUserOrdinal
			codexUserOrdinal = &value
		}
		args := append([]string{}, def.Args...)
		var onCompact func(string)
		var onThreadStarted, onThreadRethreaded func(string)
		if p.compactProxy != nil {
			onCompact = func(id string) { p.compactThread(owner, id) }
			onThreadStarted = func(id string) { p.bindThread(owner, id, false) }
			onThreadRethreaded = func(id string) { p.bindThread(owner, id, true) }
			// Codex reads its providers from config.toml. Point each of them at
			// the proxy with a command-line override rather than editing that
			// file: the user's configuration stays untouched. A ChatGPT-login
			// install has no provider to redirect, so one is synthesized and
			// selected for it; an API-key install is left alone.
			cfg, err := readCodexProviderConfig()
			if err != nil {
				// A malformed config is Codex's problem to report, not a reason
				// to refuse the session.
				log.Printf("[agent/pool] codex providers: %v", err)
			}
			routing := planCodexRouting(cfg, codexChatGPTLogin())
			if len(routing.Providers) > 0 {
				if proxyListening(fmt.Sprintf("http://127.0.0.1:%d", p.compactProxy.Port())) {
					for name, base := range routing.Providers {
						p.compactProxy.RegisterProvider(name, base)
					}
					// Built after registration: the proxy address carries the path
					// shape of the upstream it stands for.
					args = append(args, codexRoutingArgs(routing, p.compactProxy.ProviderProxyURL)...)
					if routing.Injected {
						log.Printf("[agent/pool] codex official-login provider injected base=%s proxy=127.0.0.1:%d",
							codexChatGPTBaseURL, p.compactProxy.Port())
					}
				} else {
					// Fail open: without a reachable proxy the overrides would
					// break every request, so Codex talks to its upstream directly.
					log.Printf("[agent/pool] codex routing skipped: compact proxy not reachable")
				}
			}
		}
		return p.openCodexAdapter(ctx, codex.OpenOptions{
			AgentName:             in.AgentName,
			SessionKey:            in.SessionKey,
			Model:                 in.Model,
			Effort:                in.Effort,
			FastService:           in.FastService,
			PlanMode:              in.PlanMode,
			Probe:                 in.Probe,
			RootPath:              in.RootPath,
			Command:               def.Command,
			Args:                  args,
			Env:                   channelEnv(p.runtimeChildEnv(ProtocolCodexSDK, codexChildEnv(def), ""), in.SessionChannel),
			Dedicated:             in.SessionChannel != "",
			DeveloperInstructions: in.DeveloperInstructions,
			ResumeSessionID:       in.AgentSessionID,
			ForkSessionID:         in.ForkPoint.AgentSessionID,
			CodexUserOrdinal:      codexUserOrdinal,
			OnCompact:             onCompact,
			OnThreadStarted:       onThreadStarted,
			OnThreadRethreaded:    onThreadRethreaded,
			WorkerLease:           lease,
		})
	case ProtocolACP:
		fallthrough
	default:
		env := cloneEnv(def.Env)
		if strings.EqualFold(strings.TrimSpace(in.AgentName), "antigravity") {
			// Isolated ConfigDir sessions cannot read the user's archive, so they
			// are measured but never folded — the same rule as Claude.
			env = p.antigravityCompactProxyEnv(in.AgentName, in.SessionKey, env, strings.TrimSpace(in.ConfigDir) != "")
		}
		return p.openACPAdapter(ctx, acp.OpenOptions{
			AgentName:       in.AgentName,
			SessionKey:      in.SessionKey,
			Model:           in.Model,
			Mode:            in.Mode,
			Effort:          in.Effort,
			RootPath:        in.RootPath,
			Command:         def.Command,
			Args:            def.BuildArgs(in.RootPath),
			Env:             channelEnv(p.runtimeChildEnv(ProtocolACP, env, ""), in.SessionChannel),
			Dedicated:       in.SessionChannel != "",
			Cwd:             def.ResolveCwd(in.RootPath),
			ResumeSessionID: in.AgentSessionID,
			RefreshSession:  in.Probe,
			WorkerLease:     lease,
		})
	}
}

func (p *Pool) KillAgentProcess(agentName string, wait time.Duration) (string, bool) {
	_ = wait
	def, ok := p.cfg.GetAgent(agentName)
	if !ok {
		return "", false
	}

	protocol := def.Protocol
	if protocol == "" {
		protocol = DefaultProtocol(agentName)
	}
	unlockRuntime := p.lockRuntimeGroups([]runtimeGroup{{agentName: agentName, protocol: protocol}})
	defer unlockRuntime()
	switch protocol {
	case ProtocolClaudeSDK:
		p.closeSessionsForAgent(agentName, ProtocolClaudeSDK)
		log.Printf("[agent/pool] kill_agent_process.claude_closed agent=%s", agentName)
		return "", true
	case ProtocolCodexSDK:
		p.closeSessionsForAgent(agentName, ProtocolCodexSDK)
		_ = p.codex.Close(agentName)
		log.Printf("[agent/pool] kill_agent_process.codex_closed agent=%s", agentName)
		return "", true
	case ProtocolACP:
		p.closeSessionsForAgent(agentName, ProtocolACP)
		_ = p.acp.Close(agentName)
		if hint, ok := p.acp.RecentCloseHint(agentName); ok {
			log.Printf("[agent/pool] kill_agent_process.hint agent=%s hint=%q", agentName, hint)
			return hint, true
		}
		log.Printf("[agent/pool] kill_agent_process.no_hint agent=%s", agentName)
		return "", false
	default:
		return "", false
	}
}

func (p *Pool) closeSessionsForAgent(agentName string, protocol Protocol) {
	p.closeSessions(
		p.takeSessions(func(entry *sessionEntry) bool {
			return entry.agentName == agentName && entry.protocol == protocol
		}),
	)
}

func cloneEnv(env map[string]string) map[string]string {
	if len(env) == 0 {
		return nil
	}
	out := make(map[string]string, len(env))
	for key, value := range env {
		out[key] = value
	}
	return out
}
