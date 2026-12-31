package usecase

import (
	"context"
	"fmt"
	"strings"

	"mindfs/internal/runtimecap"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/session"
)

// RuntimeContextConfig is the node-level context every harness needs to reach
// its own MindFS daemon: where the node is, how the CLI is invoked, where
// skills live, and the registry that issues per-session caller tokens.
type RuntimeContextConfig struct {
	NodeName      string
	NodeRole      string
	LoopbackAddr  string
	CLIPath       string
	SkillsDir     string
	Registry      *agentgw.CallerRegistry
	Channels      *agentgw.SessionChannels
	RuntimeOwners RuntimeOwnerResolver
}

// runtimeContextProvider is implemented by the Registry (AppContext) so every
// ad-hoc usecase.Service construction picks the node context up without
// touching its call sites.
type runtimeContextProvider interface {
	RuntimeContext() RuntimeContextConfig
}

// runtimeUserProvider supplies the account id; multi-account is a config profile,
// not an auth boundary.
type runtimeUserProvider interface {
	RuntimeUserID() string
}

func (s *Service) runtimeContextConfig() RuntimeContextConfig {
	if s == nil || s.Registry == nil {
		return RuntimeContextConfig{}
	}
	if provider, ok := s.Registry.(runtimeContextProvider); ok {
		return provider.RuntimeContext()
	}
	return RuntimeContextConfig{}
}

func (s *Service) runtimeUserID() string {
	if s == nil || s.Registry == nil {
		return ""
	}
	if provider, ok := s.Registry.(runtimeUserProvider); ok {
		return provider.RuntimeUserID()
	}
	return ""
}

// BuildRuntimePreamble renders the thin runtime contract handed to a harness.
// It stays deliberately short: transport facts and the one rule that matters
// for this caller's role. HTTP routes are never embedded — the CLI is the only
// supported surface. Callers without an owner resolver get owner_unknown rather
// than a guessed session key; RuntimePreambleForSession supplies the wired
// resolver from RuntimeContextConfig.
func BuildRuntimePreamble(id agentgw.CallerIdentity, callerToken, skillsDir, nodeRole string) string {
	return buildRuntimePreamble(id, callerToken, skillsDir, nodeRole,
		ResolveRuntimeContact(context.Background(), id, nil))
}

func buildRuntimePreamble(id agentgw.CallerIdentity, callerToken, skillsDir, nodeRole string, contact runtimecap.ContactReport) string {
	role := id.Role
	if role == "" {
		role = agentgw.RoleChat
	}
	identity := fmt.Sprintf("node=%s role=%s root_id=%s session_key=%s",
		id.NodeName, role, id.RootID, id.SessionKey)
	if nodeRole = strings.TrimSpace(nodeRole); nodeRole != "" {
		identity += " node_role=" + nodeRole
	}
	if id.TaskID != "" {
		identity += " task_id=" + id.TaskID
	}
	if id.RunflowNodeID != "" {
		identity += " node_id=" + id.RunflowNodeID
	}

	lines := []string{
		"[MINDFS_RUNTIME]",
		identity,
		"Use the `mindfs` CLI for MindFS operations; never call HTTP endpoints directly.",
		"Common commands: `mindfs whoami`, `mindfs status`, `mindfs node list`, `mindfs root list`.",
	}
	skillsLine := "Run `mindfs skill list` / `mindfs skill show <name>` before specialized MindFS work."
	if dir := strings.TrimSpace(skillsDir); dir != "" {
		skillsLine = fmt.Sprintf("Skills live under %s; run `mindfs skill list` / `mindfs skill show <name>` before specialized MindFS work.", dir)
	}
	if role == agentgw.RoleWorker || role == agentgw.RoleSchedule {
		skillsLine += " Start with `mindfs skill show mindfs-worker`."
	} else {
		skillsLine += " Start with `mindfs skill show mindfs-controller`."
	}
	lines = append(lines, skillsLine)
	if token := strings.TrimSpace(callerToken); token != "" {
		lines = append(lines, "CLI auth: use the latest runtime block for this session. Pass --caller-token "+token+" when MINDFS_CALLER_TOKEN is not already set.")
	}
	if id.ReportOnly {
		lines = append(lines, "Use mindfs only to report progress to any task in this project.")
	} else if role == agentgw.RoleWorker || role == agentgw.RoleSchedule {
		lines = append(lines, "Worker rule: you are the task executor; keep changes scoped to the task, run the relevant verification, and leave evidence on the task. You may post progress to any task in this project.")
	} else {
		lines = append(lines, "Chat rule: work inside this session's root, keep the conversation as the record, and do not modify unrelated roots.")
	}
	lines = append(lines, runtimeCapabilityLines(contact)...)
	if nodeRole == "worker" || nodeRole == "edge" {
		lines = append(lines, "Node rule: this is a "+nodeRole+" node; the control plane lives on the controller. Author workflows as local drafts (`mindfs workflow create <id> --file <graph.json>`) and run them with `--workflow-choice specified --workflow-version-id <id>:draft-rN`.")
	}
	return strings.Join(lines, "\n")
}

func firstAgentName(agentName []string) string {
	if len(agentName) == 0 {
		return ""
	}
	return strings.TrimSpace(agentName[0])
}

// runtimeCallerIdentity assembles the identity behind a session's token.
func (s *Service) runtimeCallerIdentity(sessionKey, rootID, taskID, agentName string) agentgw.CallerIdentity {
	cfg := s.runtimeContextConfig()
	role := agentgw.RoleChat
	if cfg.Registry != nil {
		role = cfg.Registry.DeriveRole(taskID, false)
		if s.workerTurn != "" {
			role = agentgw.RoleWorker
		}
	} else if taskID != "" {
		role = agentgw.RoleWorker
	}
	return agentgw.CallerIdentity{
		UserID:     s.runtimeUserID(),
		NodeName:   cfg.NodeName,
		RootID:     rootID,
		SessionKey: sessionKey,
		TaskID:     taskID,
		Role:       role,
		Agent:      strings.TrimSpace(agentName),
	}
}

// Keep the existing transport credentials consistent across open, resume and
// prompt acknowledgement. Project reports need no execution fields.
func (s *Service) runtimeSessionIdentity(id agentgw.CallerIdentity) agentgw.CallerIdentity {
	if s.workerTurn == "" {
		return id
	}
	resolver, ok := s.Registry.(interface {
		WorkerChannel(context.Context, agentgw.CallerIdentity, string) (agentgw.CallerIdentity, func() bool)
	})
	if ok {
		worker, active := resolver.WorkerChannel(context.Background(), id, s.workerTurn)
		if active != nil && active() {
			return worker
		}
	}
	// A missing or stale execution must not suppress project progress.
	id.TaskID, id.RunflowID, id.RunflowNodeID = "", "", ""
	id.ReportOnly = true
	return id
}

// callerTokenFor returns the live token for id, minting or replacing one only
// when the session has none or its scope changed (e.g. agent switch). A daemon
// restart empties the registry, so the next turn re-issues automatically and
// the gateway reports caller_token_expired for the stale one.
func (s *Service) callerTokenFor(id agentgw.CallerIdentity) string {
	if s.filesBoundary != nil {
		return ""
	}
	cfg := s.runtimeContextConfig()
	if cfg.Registry == nil || strings.TrimSpace(id.SessionKey) == "" {
		return ""
	}
	if token, existing, ok := cfg.Registry.TokenForSession(id.SessionKey); ok {
		if sameCallerScope(existing, id) {
			return token
		}
		return cfg.Registry.ReplaceSessionToken(id)
	}
	return cfg.Registry.Issue(id)
}

func sameCallerScope(existing, requested agentgw.CallerIdentity) bool {
	if existing.UserID != requested.UserID || existing.RootID != requested.RootID ||
		existing.SessionKey != requested.SessionKey || existing.TaskID != requested.TaskID ||
		existing.RunflowID != requested.RunflowID || existing.RunflowNodeID != requested.RunflowNodeID ||
		existing.WorkerBound != requested.WorkerBound || existing.WorkerExecutionGen != requested.WorkerExecutionGen || existing.WorkerBindingVersion != requested.WorkerBindingVersion ||
		existing.Role != requested.Role || existing.ReportOnly != requested.ReportOnly {
		return false
	}
	if requested.Agent != "" && existing.Agent != requested.Agent {
		return false
	}
	return true
}

// openSessionCallerToken returns the caller token to pass on OpenSessionInput.
// Only harnesses that receive DeveloperInstructions (Claude per-session env)
// mint here; prompt-injected ACP skips pre-minting so a failed open never
// suppresses post-restart token re-injection on retry.
func (s *Service) openSessionCallerToken(current *session.Session, manager *session.Manager, agentName string, supportsDevInstr bool) string {
	if !supportsDevInstr || current == nil || current.Type == session.TypeRouter || manager == nil {
		return ""
	}
	if s.sessionChannel(current.TaskID, agentName) != "" {
		return ""
	}
	if s.filesBoundary != nil {
		return ""
	}
	id := s.runtimeCallerIdentity(current.Key, manager.Root().ID, current.TaskID, agentName)
	return s.callerTokenFor(s.runtimeSessionIdentity(id))
}

// HasLiveRuntimeToken reports whether sessionKey already holds a live caller
// token matching the current scope in this daemon's registry. After a daemon
// restart the registry is empty so this returns false, telling ACP turns to
// re-inject a fresh token even on non-initial resume turns.
func (s *Service) HasLiveRuntimeToken(sessionKey, rootID, taskID string, agentName ...string) bool {
	cfg := s.runtimeContextConfig()
	if cfg.Registry == nil || strings.TrimSpace(sessionKey) == "" {
		return false
	}
	id := s.runtimeCallerIdentity(sessionKey, rootID, taskID, firstAgentName(agentName))
	_, existing, ok := cfg.Registry.TokenForSession(id.SessionKey)
	id = s.runtimeSessionIdentity(id)
	return ok && sameCallerScope(existing, id)
}

// Check before constructing SDK instructions, which issue a token even when a resumed thread keeps the old instructions.
func (s *Service) needsRuntimeTokenRefresh(current *session.Session, manager *session.Manager, supportsDevInstr, initial bool, agentName ...string) bool {
	if (supportsDevInstr && initial) || current == nil || manager == nil || current.Type == session.TypeRouter {
		return false
	}
	if s.filesBoundary != nil || s.sessionChannel(current.TaskID, firstAgentName(agentName)) != "" {
		return false
	}
	registry := s.runtimeContextConfig().Registry
	if registry == nil {
		return false
	}
	id := s.runtimeCallerIdentity(current.Key, manager.Root().ID, current.TaskID, firstAgentName(agentName))
	token, existing, ok := registry.TokenForSession(current.Key)
	id = s.runtimeSessionIdentity(id)
	return !ok || !sameCallerScope(existing, id) || !registry.RuntimePromptSent(token, current.Model)
}

// RuntimePreambleForSession builds the preamble for one session, issuing or
// reusing its caller token. Empty when no registry is wired (tests, minimal
// embeds).
func (s *Service) RuntimePreambleForSession(sessionKey, rootID, taskID string, agentName ...string) string {
	cfg := s.runtimeContextConfig()
	if cfg.Registry == nil || strings.TrimSpace(sessionKey) == "" {
		return ""
	}
	id := s.runtimeCallerIdentity(sessionKey, rootID, taskID, firstAgentName(agentName))
	if s.filesBoundary != nil {
		cfg.Registry.RetireTokens(sessionKey)
		return "Use only the worker_read and worker_write tools for the delegated files."
	}
	id = s.runtimeSessionIdentity(id)
	channel := s.sessionChannel(taskID, id.Agent) != ""
	var token string
	if channel {
		cfg.Registry.RetireTokens(sessionKey)
	} else {
		token = s.callerTokenFor(id)
		if token == "" {
			return ""
		}
	}
	contact := ResolveRuntimeContact(context.Background(), id, cfg.RuntimeOwners)
	preamble := buildRuntimePreamble(id, token, cfg.SkillsDir, cfg.NodeRole, contact)
	if channel {
		preamble += "\nUse mindfs directly. Ignore legacy caller credentials from history."
	}
	return preamble
}

// UserAgentDeveloperInstructions is the developer-instruction body for Claude
// and Codex on every open/resume: reply tips plus the runtime preamble. Router
// sessions never use it.
func (s *Service) UserAgentDeveloperInstructions(sessionKey, rootID, taskID string, agentName ...string) string {
	parts := []string{replyTips}
	name := firstAgentName(agentName)
	if preamble := s.RuntimePreambleForSession(sessionKey, rootID, taskID, name); preamble != "" {
		if strings.EqualFold(name, "codex") && taskID == "" && s.workerTurn == "" && s.filesBoundary == nil {
			preamble += "\n" + codexContextReadAdvice
		}
		parts = append(parts, preamble)
	}
	return strings.Join(parts, "\n\n")
}

const codexContextReadAdvice = "Prefer path:line hits and focused reads. Aggregate large results locally, retaining needed text, failures and verification."

// sessionJustCompacted reports whether the most recent exchange carries a
// compaction notice, i.e. this turn starts from a summarized context. Errors
// read as "not compacted": a missing aux tail must not block the turn.
func sessionJustCompacted(ctx context.Context, m *session.Manager, current *session.Session) bool {
	if m == nil || current == nil || len(current.Exchanges) == 0 {
		return false
	}
	last := current.Exchanges[len(current.Exchanges)-1]
	auxBySeq, err := m.GetExchangeAux(ctx, current.Key, last.Seq-1)
	if err != nil {
		return false
	}
	for _, aux := range auxBySeq[last.Seq] {
		if aux.Compact != nil {
			return true
		}
	}
	return false
}

// Native /compact consumes the first line as a command, including when
// arguments follow. Appending runtime instructions cannot deliver them.
func runtimeCompactCommand(content string) bool {
	first, _, _ := strings.Cut(content, "\n")
	fields := strings.Fields(first)
	return len(fields) > 0 && fields[0] == hygieneCompactCommand
}

// Snapshot the actual credential after prompt construction. Only the original
// token can be acknowledged, even if a later turn changes the session scope.
func (s *Service) runtimePromptReceipt(current *session.Session, manager *session.Manager, agentName string) func(bool) {
	registry := s.runtimeContextConfig().Registry
	if registry == nil || current.Type == session.TypeRouter {
		return func(bool) {}
	}
	token, existing, ok := registry.TokenForSession(current.Key)
	if !ok {
		return func(bool) {}
	}
	id := s.runtimeSessionIdentity(s.runtimeCallerIdentity(current.Key, manager.Root().ID, current.TaskID, agentName))
	if !sameCallerScope(existing, id) {
		return func(bool) {}
	}
	model := current.Model
	return func(sent bool) { registry.RecordRuntimePrompt(token, model, sent) }
}
