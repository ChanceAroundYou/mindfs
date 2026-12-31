package agent

import (
	"errors"
	"strings"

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
	var restricted, conflict, gateway bool
	if e != nil && !e.closing {
		token, conversation, restricted = e.proxyToken, e.conversationID, e.compactRestricted
		for _, other := range p.sessions {
			if other != nil && other != e && !other.closing && token != "" && conversation != "" && other.proxyToken == token && other.conversationID == conversation {
				conflict = true
				break
			}
		}
	}
	// The ordinary AGY chat key is prefixed by its configured agent name.
	for _, def := range p.cfg.Agents {
		if strings.HasPrefix(strings.ToLower(sessionKey), strings.ToLower(def.Name)+"-") && agyNativeCommand(def.Command, def.Args) {
			env := def.Env
			if override, ok := p.runtimeEnv[def.Name]; ok {
				env = override
			}
			gateway = !agyNativeEligible(env, def.Args)
			break
		}
	}
	p.mu.Unlock()
	if gateway {
		return nil
	}
	if conflict {
		return &AGYNativeCompactView{Status: "guarded"}
	}
	if token != "" {
		if native, exists := p.compactProxy.AGYNativeTokenStatus(token); exists && !native {
			return nil
		}
		view := p.compactProxy.AGYNativeCompactSnapshot(token, conversation, sessionKey)
		if restricted && view.Status == "ready" {
			view.Status = "guarded"
		}
		return view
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
