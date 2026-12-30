package usecase

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"mindfs/internal/runtimecap"
	"mindfs/server/internal/agentgw"
)

// RuntimeOwner identifies the contact for a project, independent of its tasks.
type RuntimeOwner struct {
	OwnerID   string
	OwnerRole string
	RootID    string
}

type RuntimeOwnerResolver interface {
	ResolveRuntimeOwner(ctx context.Context, id agentgw.CallerIdentity) (RuntimeOwner, error)
}

// ResolveRuntimeContact turns the caller's managed identity into the owner
// contact and the capabilities that are real right now. Only managed Workers
// (role worker, in the project) get an owner contact; every other role keeps
// the existing role-only preamble.
func ResolveRuntimeContact(ctx context.Context, id agentgw.CallerIdentity, resolver RuntimeOwnerResolver) runtimecap.ContactReport {
	role := id.Role
	if role == "" {
		role = agentgw.RoleChat
	}
	if role != agentgw.RoleWorker {
		return runtimecap.ContactReport{}
	}
	taskID := strings.TrimSpace(id.TaskID)
	rootID := strings.TrimSpace(id.RootID)
	sessionKey := strings.TrimSpace(id.SessionKey)
	if rootID == "" || sessionKey == "" {
		return contactUnavailable(runtimecap.CodeNoValidMandate,
			"project or managed session is unavailable")
	}
	if resolver == nil {
		return contactUnavailable(runtimecap.CodeOwnerUnknown,
			"no authoritative owner resolver is wired; owner is unknown")
	}
	owner, err := resolver.ResolveRuntimeOwner(ctx, id)
	if err != nil {
		switch {
		case errors.Is(err, runtimecap.ErrNoValidMandate):
			return contactUnavailable(runtimecap.CodeNoValidMandate, "the session is unavailable")
		case errors.Is(err, runtimecap.ErrOwnerUnknown):
			return contactUnavailable(runtimecap.CodeOwnerUnknown, "the owner for the current identity is unknown")
		default:
			return contactUnavailable(runtimecap.CodeOwnerUnknown, "owner resolution failed; owner is unknown")
		}
	}
	ownerID := strings.TrimSpace(owner.OwnerID)
	if ownerID == "" {
		return contactUnavailable(runtimecap.CodeOwnerUnknown, "the owner resolver returned no owner id")
	}
	if root := strings.TrimSpace(owner.RootID); root != "" && root != rootID {
		return contactUnavailable(runtimecap.CodeNoValidMandate,
			"the resolved owner belongs to a different project")
	}
	ownerRole := strings.TrimSpace(owner.OwnerRole)
	if ownerRole == "" {
		ownerRole = "router"
	}
	return runtimecap.ContactReport{
		Contact: &runtimecap.Contact{
			OwnerID:   ownerID,
			OwnerRole: ownerRole,
			TaskID:    taskID,
			Entries:   workerContactEntries(taskID),
		},
		Capabilities: runtimecap.WorkerCapabilities(""),
	}
}

func contactUnavailable(code, detail string) runtimecap.ContactReport {
	canonical := runtimecap.MessageFor(code)
	message := strings.TrimSpace(detail)
	switch {
	case message == "":
		message = canonical
	case canonical != "" && !strings.Contains(message, canonical):
		message += "; " + canonical
	}
	// Owner discovery does not determine whether the project can accept reports.
	reason := code
	if code == runtimecap.CodeOwnerUnknown {
		reason = ""
	}
	return runtimecap.ContactReport{
		Reason:       code,
		Message:      message,
		Capabilities: runtimecap.WorkerCapabilities(reason),
	}
}

func workerContactEntries(taskID string) []runtimecap.Entry {
	if taskID == "" {
		return []runtimecap.Entry{{Kind: runtimecap.KindTaskMessage, CLI: "mindfs task message <task_id> <message...>", MCP: "task_message", Timing: runtimecap.TimingSendAndContinue}}
	}
	return []runtimecap.Entry{
		{
			Kind:   runtimecap.KindTaskMessage,
			CLI:    "mindfs task message " + taskID + " <message...>",
			MCP:    "task_message",
			Timing: runtimecap.TimingSendAndContinue,
			Waits:  false,
			Note:   "queued for the task owner; returns immediately so the current turn continues",
		},
		{
			Kind:   runtimecap.KindTaskEscalate,
			CLI:    "mindfs task escalate " + taskID + " --action <action> --reason <reason>",
			Timing: runtimecap.TimingYieldTurn,
			Waits:  false,
			Note:   "fires an escalation event and yields the turn (exit 11)",
		},
	}
}

// runtimeCapabilityLines renders the owner contact and real entries into the
// thin runtime preamble. Non-Worker reports render nothing, keeping their
// existing line budget untouched.
func runtimeCapabilityLines(report runtimecap.ContactReport) []string {
	if report.Contact == nil && strings.TrimSpace(report.Reason) == "" {
		return nil
	}
	var lines []string
	if report.Contact != nil {
		contact := report.Contact
		owner := fmt.Sprintf("Owner: owner_id=%s role=%s", contact.OwnerID, contact.OwnerRole)
		if contact.TaskID != "" {
			owner += " task_id=" + contact.TaskID
		}
		lines = append(lines, owner+" (project contact; reports can target any card in this project).")
		entries := make([]string, 0, len(contact.Entries))
		for _, entry := range contact.Entries {
			switch entry.Kind {
			case runtimecap.KindTaskMessage:
				entries = append(entries, fmt.Sprintf("`%s` (MCP `%s`, timing=%s: accepted, then continue working; waits=false)",
					entry.CLI, entry.MCP, entry.Timing))
			default:
				entries = append(entries, fmt.Sprintf("`%s` (timing=%s: fire-and-yield, exit 11)",
					entry.CLI, entry.Timing))
			}
		}
		lines = append(lines, "Contact owner: "+strings.Join(entries, "; ")+".")
	} else {
		lines = append(lines, fmt.Sprintf("Owner unavailable (code=%s): %s.", report.Reason, report.Message))
		if send, ok := runtimecap.CapabilityByName(report, runtimecap.CapabilityMessage); ok && send.Available {
			lines = append(lines, "Report progress with `mindfs task message <task_id> <message...>` (MCP `task_message`). Acceptance does not confirm delivery.")
		}
	}
	var unavailable []string
	for _, capability := range report.Capabilities {
		if !capability.Available {
			unavailable = append(unavailable, fmt.Sprintf("%s (%s)", capability.Name, capability.Reason))
		}
	}
	if len(unavailable) > 0 {
		lines = append(lines, "Unavailable capabilities: "+strings.Join(unavailable, ", ")+
			"; do not claim durable waits, delivery receipts, or session send to the owner.")
	}
	return lines
}
