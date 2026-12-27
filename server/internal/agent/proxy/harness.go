package proxy

import (
	"path/filepath"

	"time"

	"mindfs/server/internal/agent/fold"
	"mindfs/server/internal/agent/fold/anthropic"
	"mindfs/server/internal/agent/fold/chat"
	"mindfs/server/internal/agent/fold/responses"
)

const (
	harnessClaude      = "claude"
	harnessCodex       = "codex"
	harnessAntigravity = "antigravity"
	adapterAnthropic   = "anthropic"
	adapterResponses   = "responses"
	adapterChat        = "chat"
)

type compactActions uint8

const (
	observe compactActions = 1 << iota
	calibrate
	attribute
	firstForward
	replay
	history
	allActions = observe | calibrate | attribute | firstForward | replay | history
)

// Today's writer commits all three classes atomically. A partial grant
// stays read-only until the engine can execute that subset independently.
func (a compactActions) rewrite() bool {
	return a&(firstForward|replay|history) == firstForward|replay|history
}

type hostProfile struct {
	events    bool
	protocols []string
	actions   compactActions
	policy    fold.HostPolicy
}
type hostRegistry map[string]hostProfile
type hostBinding struct {
	host, protocol, reason string
	actions                compactActions
}

func builtinHosts() hostRegistry {
	return hostRegistry{
		harnessClaude:      {true, []string{adapterAnthropic}, allActions, fold.ClaudePolicy},
		harnessCodex:       {true, []string{adapterResponses}, allActions, fold.CodexPolicy},
		harnessAntigravity: {false, []string{adapterChat}, allActions, fold.GenericPolicy},
	}
}

var registeredHosts = builtinHosts()

func (r hostRegistry) bind(host, wire string, mayRead bool) hostBinding {
	b := hostBinding{host: host, protocol: wire}
	p, ok := r[host]
	if !ok {
		b.reason = "unknown_host"
		return b
	}
	if p.events && len(p.protocols) == 0 {
		b.reason = "events_only"
		b.actions = observe
		return b
	}
	for _, protocol := range p.protocols {
		if wire == protocol {
			b.actions = p.actions
			if !mayRead {
				b.actions &= observe | calibrate | attribute
				b.reason = "no_readback"
			}
			return b
		}
	}
	b.reason = "protocol_mismatch"
	return b
}

type harnessRuntime struct {
	cfg          LiveCompactConfig
	archive      *archiveStore
	pointerCache *pointerCache
	ledger       *fold.LedgerStore
	engines      map[string]*fold.Engine
}

func buildHostEngines(rt *harnessRuntime, p hostProfile) *harnessRuntime {
	rt.engines = make(map[string]*fold.Engine, len(p.protocols))
	for _, wire := range p.protocols {
		var a fold.Adapter
		switch wire {
		case adapterAnthropic:
			a = anthropic.New()
		case adapterChat:
			a = chat.New()
		case adapterResponses:
			a = responses.New()
		default:
			continue
		}
		rt.engines[wire] = fold.NewHostEngine(rt.cfg, a, rt.archive, rt.pointerCache, p.policy)
	}
	return rt
}

func (s *Server) harnessRuntimeFor(harness string) *harnessRuntime {
	profile, ok := registeredHosts[harness]
	if !ok || len(profile.protocols) == 0 {
		return &harnessRuntime{}
	}
	s.harnessMu.Lock()
	defer s.harnessMu.Unlock()
	if rt, ok := s.harnessRuntimes[harness]; ok {
		return rt
	}
	if s.harnessRuntimes == nil {
		s.harnessRuntimes = make(map[string]*harnessRuntime)
	}
	cfg := s.liveCompact.ForHarness(harness)
	rt := &harnessRuntime{cfg: cfg}
	if harness == harnessClaude {
		rt.archive, rt.pointerCache, rt.ledger = s.archive, s.pointerCache, s.ledger
	} else if cfg.ArchiveEnabled && cfg.ArchiveDir != "" {
		dir := filepath.Join(cfg.ArchiveDir, harness)
		rt.archive = newArchiveStore(dir, time.Duration(cfg.RetentionDays)*24*time.Hour, cfg.MaxArchiveBytes)
		rt.pointerCache = newPointerCache()
		rt.ledger = fold.NewLedgerStore(filepath.Join(dir, fold.LedgerDirName))
	}
	s.harnessRuntimes[harness] = buildHostEngines(rt, profile)
	return rt
}
