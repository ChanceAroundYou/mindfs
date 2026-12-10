package usecase

import (
	"strings"

	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/session"
)

// FormatAgentMessagePrefix renders the envelope a cross-node agent message
// carries into the target agent's prompt (CUSTOM(M2)). It is empty for human
// (nil) messages. Layout:
//
//	[AGENT_MESSAGE from=<node>/<session_key> (agent=<agent>, role=<role>)]
//
// node and session_key are joined with "/"; when only one is set it stands
// alone, and when both are empty the source reads as "unknown". The
// (agent, role) group is omitted when both are empty.
func FormatAgentMessagePrefix(sender *session.ExchangeSender) string {
	if sender == nil {
		return ""
	}
	node := strings.TrimSpace(sender.FromNode)
	key := strings.TrimSpace(sender.FromSessionKey)
	var from string
	switch {
	case node != "" && key != "":
		from = node + "/" + key
	case node != "":
		from = node
	case key != "":
		from = key
	default:
		from = "unknown"
	}

	prefix := "[AGENT_MESSAGE from=" + from
	agent := strings.TrimSpace(sender.FromAgent)
	role := strings.TrimSpace(sender.FromRole)
	if agent != "" || role != "" {
		inner := ""
		if agent != "" {
			inner = "agent=" + agent
		}
		if role != "" {
			if inner != "" {
				inner += ", "
			}
			inner += "role=" + role
		}
		prefix += " (" + inner + ")"
	}
	return prefix + "]"
}

// prependAgentSenderPrefix puts the sender envelope ahead of the prompt body,
// separated by a blank line. A nil sender leaves the prompt untouched.
func prependAgentSenderPrefix(prompt string, sender *session.ExchangeSender) string {
	prefix := FormatAgentMessagePrefix(sender)
	if prefix == "" {
		return prompt
	}
	return prefix + "\n\n" + prompt
}

// turnCompletion collects the end-of-turn snapshot SendMessage hands to
// OnComplete. It lives here (not in session_send.go) to keep that file under the
// 500-line rule and to keep the completion contract next to the sender logic.
type turnCompletion struct {
	onComplete func(MessageComplete)
	agentSeq   int
	replyText  string
	model      agenttypes.ModelReport
	fired      bool
}

func newTurnCompletion(in SendMessageInput) *turnCompletion {
	return &turnCompletion{onComplete: in.OnComplete}
}

// record captures the assistant exchange seq and final reply text once the turn
// is persisted, so the eventual OnComplete carries real values.
func (c *turnCompletion) record(agentSeq int, replyText string) {
	c.agentSeq = agentSeq
	c.replyText = replyText
}

// recordModelReport captures the harness's own model account when the session
// supports it; sessions without it leave the report empty.
func (c *turnCompletion) recordModelReport(sess agenttypes.Session) {
	if c == nil || sess == nil {
		return
	}
	if reporter, ok := sess.(agenttypes.ModelReporter); ok {
		c.model = reporter.ModelReport()
	}
}

// finish fires OnComplete exactly once, regardless of which exit path the turn
// took. Early errors before the assistant row is written still fire it, so a
// waiter never hangs.
func (c *turnCompletion) finish(turnErr error) {
	if c == nil || c.fired || c.onComplete == nil {
		return
	}
	c.fired = true
	c.onComplete(MessageComplete{
		AgentExchangeSeq: c.agentSeq,
		ReplyText:        c.replyText,
		Err:              turnErr,
		Cancelled:        isCanceledTurnError(turnErr),
		ModelReport:      c.model,
	})
}

// bindInboundTurnHop records the inbound hop depth of a cross-node agent message
// on the target session's caller registry, so any outbound `session send` this
// turn issues is stamped hop+1 instead of trusting the model. The returned
// function restores the previous value and must be deferred for the turn's
// lifetime. A nil sender or a registry-less service is a no-op.
func (s *Service) bindInboundTurnHop(sessionKey string, sender *session.ExchangeSender) func() {
	if sender == nil || strings.TrimSpace(sessionKey) == "" || sender.HopDepth <= 0 {
		return func() {}
	}
	registry := s.runtimeContextConfig().Registry
	if registry == nil {
		return func() {}
	}
	previous := registry.SessionInboundHop(sessionKey)
	registry.SetSessionInboundHop(sessionKey, sender.HopDepth)
	return func() {
		registry.SetSessionInboundHop(sessionKey, previous)
	}
}
