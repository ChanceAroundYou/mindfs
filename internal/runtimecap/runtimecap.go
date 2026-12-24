// Package runtimecap holds the capability-discovery contract shared by the
// server runtime preamble, the mindfs CLI and the MCP toolset. Every surface
// uses the same reply-mode values, timing values, error codes and messages so a
// managed Worker sees one contract regardless of how it reaches its owner.
package runtimecap

import (
	"encoding/json"
	"errors"
)

// Reply modes carried in the sender envelope of a session message.
const (
	ReplyModeAsync = "async"
	ReplyModeWait  = "wait"
)

// Communication entry kinds that are real on the current tree.
const (
	KindTaskMessage  = "task_message"
	KindTaskEscalate = "task_escalate"
)

// Timing describes what sending an entry gives the sender immediately after.
const (
	TimingSendAndContinue = "send_and_continue"
	TimingYieldTurn       = "yield_turn"
)

// Stable error codes exposed by the runtime preamble, CLI and MCP. They are
// intentionally the same strings everywhere: a client must not have to guess
// whether two surfaces meant the same refusal.
const (
	CodeNoValidMandate     = "no_valid_mandate"
	CodeOwnerUnknown       = "owner_unknown"
	CodeWaitUnavailable    = "wait_unavailable"
	CodeReceiptUnavailable = "receipt_unavailable"
)

// Capability names reported by ContactReport.Capabilities.
const (
	CapabilityMessage         = "message"
	CapabilitySendAndContinue = "send_and_continue"
	CapabilityWait            = "wait"
	CapabilityDeliveryReceipt = "delivery_receipt"
)

// HintTaskMessage is the one real redirect hint for agent messages aimed at a
// task-bound or owner channel.
const HintTaskMessage = "mindfs task message"

// Sentinel errors a RuntimeOwnerResolver returns so the capability layer does
// not have to parse strings to distinguish "no delegation" from "unknown".
var (
	ErrNoValidMandate = errors.New("runtimecap: no valid mandate")
	ErrOwnerUnknown   = errors.New("runtimecap: owner unknown")
)

// Entry is one communication entry the current managed identity can actually
// use. CLI and MCP carry the exact call shapes; Timing tells whether sending
// ends the current turn (escalate) or returns so the worker keeps working.
type Entry struct {
	Kind   string `json:"kind"`
	CLI    string `json:"cli,omitempty"`
	MCP    string `json:"mcp,omitempty"`
	Timing string `json:"timing"`
	Waits  bool   `json:"waits"`
	Note   string `json:"note,omitempty"`
}

// Contact is the logically resolved owner plus the entries that work from the
// caller's current task. OwnerID is a logical identity, never a session key.
type Contact struct {
	OwnerID   string  `json:"owner_id"`
	OwnerRole string  `json:"owner_role"`
	TaskID    string  `json:"task_id"`
	Entries   []Entry `json:"entries"`
}

// Availability records a capability state. Available=false always names the
// reason code; unimplemented reliable delivery (3a) and durable wait (4a) must
// be reported false rather than omitted.
type Availability struct {
	Name      string `json:"name"`
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
}

// ContactReport is the capability view for one identity.
type ContactReport struct {
	Contact      *Contact       `json:"contact,omitempty"`
	Reason       string         `json:"reason,omitempty"`
	Message      string         `json:"message,omitempty"`
	Capabilities []Availability `json:"capabilities,omitempty"`
}

// MessageFor returns the canonical guidance for a capability code.
func MessageFor(code string) string {
	switch code {
	case CodeNoValidMandate:
		return "no valid mandate for this managed identity; do not guess an owner or use another task's channel"
	case CodeOwnerUnknown:
		return "owner could not be resolved from the current identity; do not guess an owner or session key"
	case CodeWaitUnavailable:
		return "wait is unavailable on this channel; use mindfs task message (async: accepted, then continue working)"
	case CodeReceiptUnavailable:
		return "delivery receipts are unavailable; do not claim delivery was confirmed"
	default:
		return ""
	}
}

// IsCapabilityCode reports whether code is one of the shared capability codes.
func IsCapabilityCode(code string) bool {
	switch code {
	case CodeNoValidMandate, CodeOwnerUnknown, CodeWaitUnavailable, CodeReceiptUnavailable:
		return true
	default:
		return false
	}
}

// WorkerCapabilities lists what a managed Worker may rely on. reason is the
// contact failure code when the owner could not be resolved; wait and reliable
// delivery receipts are always unavailable until 4a and 3a land.
func WorkerCapabilities(reason string) []Availability {
	sendAvailable := reason == ""
	return []Availability{
		{Name: CapabilityMessage, Available: sendAvailable, Reason: reason},
		{Name: CapabilitySendAndContinue, Available: sendAvailable, Reason: reason},
		{Name: CapabilityWait, Available: false, Reason: CodeWaitUnavailable},
		{Name: CapabilityDeliveryReceipt, Available: false, Reason: CodeReceiptUnavailable},
	}
}

// CapabilityByName returns the named availability from a report.
func CapabilityByName(report ContactReport, name string) (Availability, bool) {
	for _, capability := range report.Capabilities {
		if capability.Name == name {
			return capability, true
		}
	}
	return Availability{}, false
}

// ErrorBody renders the structured body CLI and MCP return for a capability
// rejection. It is used by the CLI's agentGatewayError and MCP error text so
// both surfaces show the same code, message, timing and hint.
func ErrorBody(code, message string) []byte {
	if message == "" {
		message = MessageFor(code)
	}
	payload := map[string]any{
		"code":    code,
		"message": message,
	}
	switch code {
	case CodeWaitUnavailable:
		payload["timing"] = TimingSendAndContinue
		payload["hint"] = HintTaskMessage
	case CodeNoValidMandate, CodeOwnerUnknown:
		payload["hint"] = "do not guess an owner or channel"
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return []byte(`{"code":"` + code + `"}`)
	}
	return encoded
}
