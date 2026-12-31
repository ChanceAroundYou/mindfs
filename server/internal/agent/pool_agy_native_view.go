package agent

import (
	"errors"

	"mindfs/server/internal/agent/proxy"
)

type AGYNativeCompactSetting = proxy.AGYNativeCompactSetting
type AGYNativeCompactView = proxy.AGYNativeCompactView

func (p *Pool) AGYNativeCompactSetting() (AGYNativeCompactSetting, error) {
	if p == nil || p.compactProxy == nil {
		return AGYNativeCompactSetting{}, nil
	}
	return p.compactProxy.AGYNativeCompactSetting()
}

func (p *Pool) SetAGYNativeCompactEnabled(enabled bool) (AGYNativeCompactSetting, error) {
	if p == nil || p.compactProxy == nil {
		return AGYNativeCompactSetting{}, errors.New("native compact unavailable")
	}
	return p.compactProxy.SetAGYNativeCompactEnabled(enabled)
}

func (p *Pool) AGYNativeCompactSnapshot(sessionKey string) *AGYNativeCompactView {
	if p == nil || p.compactProxy == nil {
		return &AGYNativeCompactView{Status: "guarded"}
	}
	p.mu.Lock()
	e := p.sessions[sessionKey]
	var token, conversation string
	var restricted, conflict bool
	if e != nil && !e.closing {
		token, conversation, restricted = e.proxyToken, e.conversationID, e.compactRestricted
	}
	if token != "" && conversation != "" {
		for _, other := range p.sessions {
			if other != nil && other != e && !other.closing &&
				other.proxyToken == token && other.conversationID == conversation {
				conflict = true
				break
			}
		}
	}
	def, configured := p.cfg.GetAgent("antigravity")
	p.mu.Unlock()

	if conflict {
		return &AGYNativeCompactView{Status: "guarded"}
	}
	if token != "" {
		view := p.compactProxy.AGYNativeCompactSnapshot(token, conversation, sessionKey)
		if view != nil && restricted && view.Status == "ready" {
			view.Status = "guarded"
		}
		return view
	}
	// Only unbound sessions need to infer their transport from configuration.
	if configured && agyNativeCommand(def.Command, def.Args) &&
		!agyNativeEligible(p.runtimeChildEnv(ProtocolACP, def.Env, ""), def.Args) {
		return nil
	}
	view := p.compactProxy.AGYNativeCompactSnapshot("", "", sessionKey)
	if restricted && view.Status == "unknown" {
		view.Status = "guarded"
	}
	if view.Results == 0 && len(p.compactProxy.SessionFoldUsage(sessionKey)) > 0 {
		return nil
	}
	return view
}
