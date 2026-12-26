package usecase

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"mindfs/server/internal/kanban"
	"mindfs/server/internal/session"
)

func TestLCHandoffRoundTrip(t *testing.T) {
	for _, role := range lcHandoffRoles {
		role := role
		t.Run(role.name, func(t *testing.T) {
			fx := lcNewHandoffFixture(t, role)
			ctx := context.Background()

			current := fx.reloadSession()
			linesBefore := current.AgentCtxSeq["claude"]
			startup := fx.service.BuildPrompt(BuildPromptInput{
				Session: current, Manager: fx.manager, Agent: "claude",
				Message: lcHandoffMessage, IsInitial: true, LinesBeforeThisTurn: &linesBefore,
			})
			fx.assertHandoffPrompt(t, "startup", startup, HandoffTriggerStartup)
			lcAssertHistoryStats(t, startup, 200, 200, 0, 1, 1, false)
			facts := lcHandoffSection(t, startup, "authoritative_facts")
			for _, want := range []string{
				"role=" + string(mapRole(role)),
				"session_key=" + fx.session.Key,
				"wait_id=" + fx.waitID,
				"owner_ref=" + fx.role.ownerRef,
				"follows logical responsibility",
			} {
				if !strings.Contains(facts, want) {
					t.Fatalf("startup authoritative facts missing %q:\n%s", want, facts)
				}
			}

			compact := fx.service.BuildPrompt(BuildPromptInput{
				Session: current, Manager: fx.manager, Agent: "claude",
				Message: lcHandoffMessage, JustCompacted: true, LinesBeforeThisTurn: &linesBefore,
			})
			fx.assertHandoffPrompt(t, "compact", compact, HandoffTriggerCompact)
			lcAssertHistoryStats(t, compact, 200, 200, 0, 1, 1, false)
			recent := lcHandoffSection(t, compact, "recent_context")
			if !strings.Contains(recent, "turn-10 block-19 historical detail") {
				t.Fatalf("compact handoff did not load actual recent text:\n%s", recent)
			}
			if strings.Contains(recent, lcHandoffReasoning) || strings.Contains(compact, "sk-TESTSECRET") {
				t.Fatalf("compact handoff copied private reasoning or credential:\n%s", compact)
			}

			codexSeen := 0
			switchPrompt := fx.service.BuildPrompt(BuildPromptInput{
				Session: current, Manager: fx.manager, Agent: "codex",
				Message: lcHandoffMessage, AgentCtxSeq: &codexSeen, LinesBeforeThisTurn: &linesBefore,
			})
			fx.assertHandoffPrompt(t, "switch", switchPrompt, HandoffTriggerSwitch)
			lcAssertHistoryStats(t, switchPrompt, 200, 200, 0, 1, 1, false)

			// 1) 旧写者停止未能确认：先挡旧绑定，但不推进代次、不投递、不迁等待。
			blocked, err := fx.service.RebindHandoff(ctx, fx.rebindRequest("claude", "codex", role.authority))
			if err != nil {
				t.Fatalf("RebindHandoff blocked: %v", err)
			}
			if blocked.Status != HandoffRebindBlocked || blocked.BlockedReason != HandoffBlockedWritersUnconfirmed {
				t.Fatalf("blocked rebind = %+v, want blocked writers unconfirmed", blocked)
			}
			if !blocked.Fenced || blocked.NewGeneration != blocked.OldGeneration {
				t.Fatalf("blocked rebind advanced/failed fence: %+v", blocked)
			}
			if err := HandoffCheckBindingAction(fx.rootID, fx.session.Key, blocked.OldGeneration); !errors.Is(err, ErrHandoffBindingStale) {
				t.Fatalf("old binding action after fence = %v, want stale", err)
			}
			if fx.runtime.deliverCalls != 0 || len(fx.runtime.switchCalls) != 0 {
				t.Fatalf("blocked rebind delivered/switched: deliver=%d switch=%d", fx.runtime.deliverCalls, len(fx.runtime.switchCalls))
			}
			if wait := fx.waitStatus(fx.waitID); wait.Status != kanban.ProjectWaitStatusWaiting || wait.OwnerRef != fx.role.ownerRef {
				t.Fatalf("wait changed during blocked rebind: %+v", wait)
			}

			// 2) 确认停写期间收到新结果；确认后推进代次再投递完整交接。
			fx.env.confirmed = true
			fx.env.onConfirm = fx.appendNewResultDuringSwitch
			fx.runtime.nextThreadID = "thread-codex"
			delivered, err := fx.service.RebindHandoff(ctx, fx.rebindRequest("claude", "codex", role.authority))
			if err != nil {
				t.Fatalf("RebindHandoff delivered: %v", err)
			}
			if delivered.Status != HandoffRebindDelivered || !delivered.Delivered || !delivered.Fenced ||
				delivered.OldGeneration != 1 || delivered.NewGeneration != 2 {
				t.Fatalf("delivered rebind = %+v", delivered)
			}
			if err := HandoffCheckBindingAction(fx.rootID, fx.session.Key, delivered.OldGeneration); !errors.Is(err, ErrHandoffBindingStale) {
				t.Fatalf("old binding accepted after advance: %v", err)
			}
			if err := HandoffCheckBindingAction(fx.rootID, fx.session.Key, delivered.NewGeneration); err != nil {
				t.Fatalf("new binding rejected after advance: %v", err)
			}
			if fx.runtime.deliverCalls != 1 || len(fx.runtime.switchCalls) != 1 || fx.runtime.restoreCalls != 0 || fx.runtime.rebuildCalls != 0 {
				t.Fatalf("runtime calls deliver=%d switch=%d restore=%d rebuild=%d",
					fx.runtime.deliverCalls, len(fx.runtime.switchCalls), fx.runtime.restoreCalls, fx.runtime.rebuildCalls)
			}
			if got := fx.runtime.switchCalls[0]; got.FromAgent != "claude" || got.ToAgent != "codex" || got.Authority != role.authority {
				t.Fatalf("switch request = %+v", got)
			}
			prompt := fx.runtime.prompts[0]
			fx.assertHandoffPrompt(t, "switch", prompt, HandoffTriggerSwitch)
			lcAssertHistoryStats(t, prompt, 202, 200, 2, 1, 1, false)
			facts = lcHandoffSection(t, prompt, "authoritative_facts")
			for _, want := range []string{"M worktree/train.py", "python train.py", "wait_id=" + fx.waitID, "owner_ref=" + fx.role.ownerRef} {
				if !strings.Contains(facts, want) {
					t.Fatalf("delivered authoritative facts missing %q:\n%s", want, facts)
				}
			}
			recent = lcHandoffSection(t, prompt, "recent_context")
			if !strings.Contains(recent, lcHandoffNewResult) || !strings.Contains(recent, "arrived_during_switch=true") {
				t.Fatalf("new result arrived during switch missing:\n%s", recent)
			}
			if !strings.Contains(prompt, "attachment_missing") || strings.Count(prompt, lcHandoffMessage) != 1 {
				t.Fatalf("missing attachment evidence or current message duplication:\n%s", prompt)
			}
			if !fx.runtime.rerunHonored || fx.runtime.rerunCalls != 0 || !fx.runtime.usedNewResult ||
				fx.runtime.paidCalls != 0 || len(fx.runtime.actions) != 1 || fx.runtime.actions[0] != "continue" {
				t.Fatalf("fake harness actions = %+v", fx.runtime)
			}
			if wait := fx.waitStatus(fx.waitID); wait.Status != kanban.ProjectWaitStatusWaiting || wait.OwnerRef != fx.role.ownerRef {
				t.Fatalf("wait was rebound to old thread or cancelled: %+v", wait)
			}

			// 3) 往返回原 Harness：可达原生线程增量补 2 个新块，不重复注入 200 个旧块。
			fx.env.onConfirm = nil
			fx.runtime.nextThreadID = "thread-claude"
			returned, err := fx.service.RebindHandoff(ctx, fx.rebindRequest("codex", "claude", role.authority))
			if err != nil {
				t.Fatalf("RebindHandoff return: %v", err)
			}
			if returned.Status != HandoffRebindDelivered || returned.OldGeneration != 2 || returned.NewGeneration != 3 || returned.RebuiltThread {
				t.Fatalf("return rebind = %+v", returned)
			}
			if fx.runtime.deliverCalls != 2 || len(fx.runtime.switchCalls) != 2 || fx.runtime.restoreCalls != 1 || fx.runtime.rebuildCalls != 0 {
				t.Fatalf("return runtime deliver=%d switch=%d restore=%d rebuild=%d",
					fx.runtime.deliverCalls, len(fx.runtime.switchCalls), fx.runtime.restoreCalls, fx.runtime.rebuildCalls)
			}
			returnPrompt := fx.runtime.prompts[1]
			fx.assertHandoffPrompt(t, "switch", returnPrompt, HandoffTriggerSwitch)
			lcAssertHistoryStats(t, returnPrompt, 202, 2, 200, 1, 1, true)
			recent = lcHandoffSection(t, returnPrompt, "recent_context")
			if !strings.Contains(recent, lcHandoffNewResult) || strings.Contains(recent, "turn-10 block-19") {
				t.Fatalf("incremental return reloaded old history or missed new blocks:\n%s", recent)
			}
			if strings.Contains(lcHandoffSection(t, returnPrompt, "authoritative_facts"), "方案B已废弃") == false {
				t.Fatalf("authoritative facts lost after round trip:\n%s", returnPrompt)
			}

			// 4) 额度耗尽：不自动换 Harness、不投递；恢复后继续原工作。
			quotaReq := fx.rebindRequest("claude", "codex", HandoffAuthorityAuto)
			quotaReq.QuotaExhausted = true
			quotaGen := HandoffBindingGeneration(fx.rootID, fx.session.Key)
			quota, err := fx.service.RebindHandoff(ctx, quotaReq)
			if err != nil {
				t.Fatalf("quota rebind: %v", err)
			}
			if quota.Status != HandoffRebindBlocked || quota.BlockedReason != HandoffBlockedQuotaExhausted ||
				quota.NewGeneration != quotaGen || fx.runtime.deliverCalls != 2 || len(fx.runtime.switchCalls) != 2 {
				t.Fatalf("quota rebind = %+v runtime=%+v", quota, fx.runtime)
			}
			if !strings.Contains(quota.Notice, "preserve the scene") || !strings.Contains(quota.Notice, "do not pay") {
				t.Fatalf("quota notice = %q", quota.Notice)
			}
			if err := HandoffCheckBindingAction(fx.rootID, fx.session.Key, quotaGen); err != nil {
				t.Fatalf("quota exhaustion disrupted active binding: %v", err)
			}
			if wait := fx.waitStatus(fx.waitID); wait.Status != kanban.ProjectWaitStatusWaiting {
				t.Fatalf("wait lost after quota exhaustion: %+v", wait)
			}
			recoveredReq := fx.rebindRequest("claude", "claude", HandoffAuthorityAuto)
			fx.runtime.nextThreadID = "thread-claude-recovered"
			recovered, err := fx.service.RebindHandoff(ctx, recoveredReq)
			if err != nil || recovered.Status != HandoffRebindDelivered || recovered.NewGeneration != quotaGen+1 {
				t.Fatalf("recovered rebind = %+v err=%v", recovered, err)
			}

			// 5) 原生恢复失败：不改 Harness，同一 Harness 重建线程并用完整最近原文交接。
			fx.runtime.reachable["thread-claude-recovered"] = false
			fx.runtime.nextThreadID = "thread-claude-rebuilt"
			beforeDeliver := fx.runtime.deliverCalls
			beforeSwitch := len(fx.runtime.switchCalls)
			beforeGen := HandoffBindingGeneration(fx.rootID, fx.session.Key)
			rebuilt, err := fx.service.RebindHandoff(ctx, fx.rebindRequest("claude", "claude", HandoffAuthorityAuto))
			if err != nil {
				t.Fatalf("restore failure rebind: %v", err)
			}
			if rebuilt.Status != HandoffRebindDelivered || !rebuilt.RebuiltThread || !rebuilt.OldThreadUnreachable ||
				rebuilt.OldGeneration != beforeGen || rebuilt.NewGeneration != beforeGen+1 {
				t.Fatalf("restore failure rebind = %+v", rebuilt)
			}
			if fx.runtime.rebuildCalls != 1 || fx.runtime.rebuilds[0].Agent != "claude" ||
				len(fx.runtime.switchCalls) != beforeSwitch || fx.runtime.deliverCalls != beforeDeliver+1 {
				t.Fatalf("restore failure switched harness or rebuilt wrong agent: %+v", fx.runtime)
			}
			rebuiltPrompt := fx.runtime.prompts[len(fx.runtime.prompts)-1]
			fx.assertHandoffPrompt(t, "switch", rebuiltPrompt, HandoffTriggerSwitch)
			lcAssertHistoryStats(t, rebuiltPrompt, 202, 200, 2, 1, 1, false)
			if !strings.Contains(lcHandoffSection(t, rebuiltPrompt, "missing_evidence"), "old_thread_unreachable") {
				t.Fatalf("rebuilt prompt lacks old_thread_unreachable:\n%s", rebuiltPrompt)
			}
			if !strings.Contains(lcHandoffSection(t, rebuiltPrompt, "recent_context"), "turn-10 block-19 historical detail") {
				t.Fatalf("rebuilt prompt did not reload recent original text:\n%s", rebuiltPrompt)
			}
			if !fx.runtime.reportedMissing || fx.runtime.rerunCalls != 0 {
				t.Fatalf("rebuilt harness actions = %+v", fx.runtime)
			}
			if last := fx.runtime.deliveries[len(fx.runtime.deliveries)-1]; last.Agent != "claude" {
				t.Fatalf("restore failure changed harness to %q", last.Agent)
			}
			if err := HandoffCheckBindingAction(fx.rootID, fx.session.Key, beforeGen); !errors.Is(err, ErrHandoffBindingStale) {
				t.Fatalf("old generation accepted after rebuild: %v", err)
			}
			if err := HandoffCheckBindingAction(fx.rootID, fx.session.Key, rebuilt.NewGeneration); err != nil {
				t.Fatalf("new generation rejected after rebuild: %v", err)
			}
		})
	}
}

func (fx *lcHandoffFixture) assertHandoffPrompt(t *testing.T, name, prompt string, trigger HandoffTrigger) {
	t.Helper()
	header := "[MINDHANDOFF]\ntrigger: " + string(trigger) + "\nrole: " + string(mapRole(fx.role)) + "\n"
	if !strings.Contains(prompt, header) {
		t.Fatalf("%s prompt missing handoff header %q:\n%s", name, header, prompt)
	}
	for _, section := range []string{
		"authoritative_facts", "unprocessed_messages", "recent_context",
		"history_index", "attachments", "missing_evidence",
	} {
		if _, ok := lcTryHandoffSection(prompt, section); !ok {
			t.Fatalf("%s prompt missing section %q:\n%s", name, section, prompt)
		}
	}
	if strings.Count(prompt, lcHandoffMessage) != 1 {
		t.Fatalf("%s prompt current message count = %d, want 1:\n%s", name, strings.Count(prompt, lcHandoffMessage), prompt)
	}
	for _, forbidden := range []string{lcHandoffReasoning, lcHandoffSecret, "sk-TOOLSECRET999999", "PROCESSED_OLD_MESSAGE_SHOULD_NOT_APPEAR", fx.otherWaitID} {
		if strings.Contains(prompt, forbidden) {
			t.Fatalf("%s prompt leaked %q:\n%s", name, forbidden, prompt)
		}
	}
	facts := lcHandoffSection(t, prompt, "authoritative_facts")
	for _, want := range []string{"禁止重跑", "方案B已废弃"} {
		if !strings.Contains(facts, want) {
			t.Fatalf("%s authoritative facts missing %q:\n%s", name, want, facts)
		}
	}
	waitLine := "wait_id=" + fx.waitID
	if !strings.Contains(facts, waitLine) || !strings.Contains(facts, "owner_ref="+fx.role.ownerRef) {
		t.Fatalf("%s wait not bound to logical owner:\n%s", name, facts)
	}
	if !strings.Contains(lcHandoffSection(t, prompt, "unprocessed_messages"), "NEW_MESSAGE_FROM_ROUTER") {
		t.Fatalf("%s unprocessed message missing:\n%s", name, prompt)
	}
	attachments := lcHandoffSection(t, prompt, "attachments")
	if !strings.Contains(attachments, "status=present") || !strings.Contains(attachments, "status=missing") ||
		!strings.Contains(attachments, "missing-report.pdf") {
		t.Fatalf("%s attachment refs incomplete:\n%s", name, attachments)
	}
	if !strings.Contains(lcHandoffSection(t, prompt, "missing_evidence"), "attachment_missing") {
		t.Fatalf("%s missing evidence lacks attachment_missing:\n%s", name, prompt)
	}
	stats := lcHandoffSection(t, prompt, "history_index")
	if !strings.Contains(stats, "full history is queryable by time, message, keyword, or task") ||
		!strings.Contains(stats, "blocks.jsonl") {
		t.Fatalf("%s history index not queryable/pointing at blocks:\n%s", name, stats)
	}
}

func lcAssertHistoryStats(t *testing.T, prompt string, total, loaded, skipped, reasoning, tool int, incremental bool) {
	t.Helper()
	section := lcHandoffSection(t, prompt, "history_index")
	want := "stats: total_body_blocks=" + itoa(total) +
		" loaded_blocks=" + itoa(loaded) +
		" skipped_blocks=" + itoa(skipped) +
		" reasoning_excluded=" + itoa(reasoning) +
		" tool_blocks_excluded=" + itoa(tool) +
		" incremental=" + boolText(incremental)
	if !strings.Contains(section, want) {
		t.Fatalf("history stats missing %q:\n%s", want, section)
	}
}

func lcHandoffSection(t *testing.T, prompt, name string) string {
	t.Helper()
	section, ok := lcTryHandoffSection(prompt, name)
	if !ok {
		t.Fatalf("prompt missing handoff section %q:\n%s", name, prompt)
	}
	return section
}

func lcTryHandoffSection(prompt, name string) (string, bool) {
	marker := "[" + name + "]\n"
	start := strings.Index(prompt, marker)
	if start < 0 {
		return "", false
	}
	rest := prompt[start+len(marker):]
	end := strings.Index(rest, "\n[")
	if end < 0 {
		return rest, true
	}
	return rest[:end], true
}

func itoa(v int) string { return strconv.Itoa(v) }

func boolText(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

type lcContradictoryStop struct{ *lcHandoffEnv }

func (e lcContradictoryStop) StopOldWriters(context.Context, HandoffRebindRequest) (HandoffStopReport, error) {
	return HandoffStopReport{ConfirmedStopped: true, RemainingWriters: e.writers}, nil
}

func TestLCHandoffRoundTripRejectsUnsafeRebind(t *testing.T) {
	for _, role := range lcHandoffRoles {
		t.Run(role.name, func(t *testing.T) {
			fx := lcNewHandoffFixture(t, role)
			fx.env.confirmed = true
			wrong := HandoffAuthorityRouter
			if role.authority == wrong {
				wrong = HandoffAuthorityUser
			}
			valid := fx.rebindRequest("claude", "codex", role.authority)
			for name, change := range map[string]func(*HandoffRebindRequest){
				"wrong authority":   func(r *HandoffRebindRequest) { r.Authority = wrong },
				"unknown authority": func(r *HandoffRebindRequest) { r.Authority = "other" },
				"unknown source":    func(r *HandoffRebindRequest) { r.FromAgent = ""; r.Authority = HandoffAuthorityAuto },
				"wrong root":        func(r *HandoffRebindRequest) { r.RootID = "wrong" },
				"wrong role":        func(r *HandoffRebindRequest) { r.Role = "other" },
			} {
				req := valid
				change(&req)
				result, err := fx.service.RebindHandoff(t.Context(), req)
				if err == nil && result.Status != HandoffRebindBlocked || fx.env.inspectCalls != 0 || HandoffBindingFenced(fx.rootID, fx.session.Key) {
					t.Fatalf("%s allowed unexpected side effects: status=%s inspections=%d", name, result.Status, fx.env.inspectCalls)
				}
			}
			valid.Environment = lcContradictoryStop{fx.env}
			result, err := fx.service.RebindHandoff(t.Context(), valid)
			if err != nil || result.BlockedReason != HandoffBlockedWritersUnconfirmed || !HandoffBindingFenced(fx.rootID, fx.session.Key) || result.NewGeneration != result.OldGeneration || fx.runtime.deliverCalls != 0 || len(fx.runtime.switchCalls) != 0 {
				t.Fatalf("conflicting writer report: status=%s switches=%d err=%v", result.Status, len(fx.runtime.switchCalls), err)
			}
		})
	}
}

func TestLCHandoffRoundTripRequiresExplicitWiring(t *testing.T) {
	fx := lcNewHandoffFixture(t, lcHandoffRoles[0])
	plain := &Service{}
	prompt := plain.BuildPrompt(BuildPromptInput{Session: fx.reloadSession(), Manager: fx.manager, Agent: "claude", Message: lcHandoffMessage, IsInitial: true})
	if strings.Contains(prompt, "[MINDHANDOFF]") {
		t.Fatal("unconfigured service injected history before 8a")
	}
}

// A router switch can carry an explicitly wired handoff, but must never ask
// the isolated Codex runtime to look for conversation files on disk.
func TestLCCodexRouterPromptBoundaries(t *testing.T) {
	fx := lcNewHandoffFixture(t, lcHandoffRoleCase{name: "router", sessionType: session.TypeRouter, authority: HandoffAuthorityUser})
	current := fx.reloadSession()
	seen, lines := 0, current.AgentCtxSeq["claude"]
	in := BuildPromptInput{Session: current, Manager: fx.manager, Agent: "codex", Message: lcHandoffMessage, AgentCtxSeq: &seen, LinesBeforeThisTurn: &lines}
	if got := (&Service{}).BuildPrompt(in); got != lcHandoffMessage {
		t.Fatal("unwired router received history")
	}
	const envelope = "  project envelope with significant whitespace \n"
	in.RouterTurnEnvelope = envelope
	if got := fx.service.BuildPrompt(in); got != envelope {
		t.Fatal("router envelope was altered")
	}
	in.RouterTurnEnvelope = ""
	in.TurnScopedTools = true
	if got := fx.service.BuildPrompt(in); got != lcHandoffMessage {
		t.Fatal("turn-scoped router received previous context")
	}
	in.TurnScopedTools = false
	got := fx.service.BuildPrompt(in)
	if strings.Contains(got, switchHintProbe) || strings.Count(got, "[MINDHANDOFF]") != 1 {
		t.Fatal("explicit switch must receive just one packet without a migration hint")
	}
}
