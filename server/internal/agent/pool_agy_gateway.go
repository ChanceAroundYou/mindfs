package agent

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"net/url"
	"os"
	"strings"

	"mindfs/server/internal/agent/proxy"
)

// antigravityCompactProxyEnv points an Antigravity session at the live-compact
// proxy when the agent is already configured for gateway mode.
//
// `agy` switches its model traffic to OpenAI Chat Completions as soon as
// AGY_LLM_GATEWAY_URL is set. This path proxies those model requests; the
// native tool-result hook handles sessions without a gateway. Without a URL there is
// no OpenAI-compatible backend to forward to, and the session keeps its normal
// OAuth path untouched.
func (p *Pool) antigravityCompactProxyEnv(agentName, sessionKey string, env map[string]string, observeOnly bool) map[string]string {
	return p.antigravityCompactProxyEnvForProcess(agentName, sessionKey, env, observeOnly, false)
}

func (p *Pool) antigravityCompactProxyEnvForProcess(agentName, sessionKey string, env map[string]string, observeOnly, dedicated bool) map[string]string {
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
	gatewayProxy, explicit := env["AGY_LLM_GATEWAY_PROXY_URL"]
	if !explicit {
		gatewayProxy = os.Getenv("AGY_LLM_GATEWAY_PROXY_URL")
	}
	if strings.TrimSpace(gatewayProxy) != "" {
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
	if !dedicated && p.antigravityProcessRunning(agentName) {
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
	stale := ""
	if !dedicated {
		if p.antigravityProxyBindings == nil {
			p.antigravityProxyBindings = make(map[string]string)
		}
		stale = p.antigravityProxyBindings[agentName]
		p.antigravityProxyBindings[agentName] = tok
	}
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
