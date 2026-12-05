package chat

import "mindfs/server/internal/agent/fold"

// Adapter is the OpenAI Chat Completions implementation of fold.Adapter. It
// holds no state: one value serves every session, and the engine keeps the
// per-session bookkeeping.
//
// Antigravity's gateway mode sends this wire format (`/v1/chat/completions`)
// with the whole conversation in `messages`: assistant tool calls and the
// `role:"tool"` messages that answer them. Folding replaces the content string
// of an answered tool result with a pointer; assistant messages, system
// prompts, and open calls are never rewritten.
type Adapter struct{}

// New returns the adapter for Chat Completions requests.
func New() Adapter { return Adapter{} }

// A chat adapter is a complete fold.Adapter; the compiler checks it here rather
// than at the one call site that wires it into the engine.
var _ fold.Adapter = Adapter{}

// Name identifies this adapter in logs and in the server's engine table.
func (Adapter) Name() string { return "chat" }

// Scan parses the request body into rounds of paired tool results.
func (Adapter) Scan(body []byte) (*fold.Conversation, error) {
	req, err := scanWireRequest(body)
	if err != nil {
		return nil, err
	}
	return conversation(body, req), nil
}
