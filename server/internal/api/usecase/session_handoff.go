package usecase

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"mindfs/server/internal/session"
)

type handoffBuildInput struct {
	Session         *session.Session
	Manager         *session.Manager
	Agent           string
	Trigger         HandoffTrigger
	Scope           HandoffScope
	Role            HandoffRole
	Generation      int64
	Providers       HandoffProviders
	CursorSeq       int
	Incremental     bool
	ForceFullRecent bool
	FenceSeq        int
	QuotaExhausted  bool
	RebindFacts     []HandoffFactLine
	ExtraMissing    []HandoffMissingEvidence
	Now             time.Time
}

func handoffRoleForSession(sess *session.Session) HandoffRole {
	if sess != nil && sess.Type == session.TypeRouter {
		return HandoffRoleRouter
	}
	if sess != nil && strings.TrimSpace(sess.TaskID) != "" {
		return HandoffRoleWorker
	}
	return HandoffRoleChat
}

func handoffDefaultOwnerRef(role HandoffRole, sess *session.Session) string {
	if sess == nil {
		return ""
	}
	switch role {
	case HandoffRoleWorker:
		if taskID := strings.TrimSpace(sess.TaskID); taskID != "" {
			return "owner:task:" + taskID
		}
	case HandoffRoleRouter:
		return "owner:router:" + sess.Key
	default:
		return "owner:chat:" + sess.Key
	}
	return "owner:session:" + sess.Key
}

func (s *Service) appendHandoffPrompt(in BuildPromptInput, prompt string) string {
	trigger, ok := handoffPromptTrigger(in)
	if !ok {
		return prompt
	}
	// 8a 分阶段接线。未装配交接数据源的普通入口保留原提示，避免额外读取会话历史。
	providers := s.handoffProviders()
	if providers.Messages == nil && providers.Attachments == nil && providers.Waits == nil && providers.Facts == nil {
		return prompt
	}
	role := handoffRoleForSession(in.Session)
	rootID := in.Manager.Root().ID
	scope := HandoffScope{
		RootID: rootID, SessionKey: in.Session.Key,
		TaskID:   strings.TrimSpace(in.Session.TaskID),
		OwnerRef: handoffDefaultOwnerRef(role, in.Session),
	}
	cursor := 0
	incremental := false
	if trigger == HandoffTriggerSwitch {
		cursor = handoffPromptCursor(in)
		incremental = cursor > 0
	}
	packet := s.buildHandoffPacket(context.Background(), handoffBuildInput{
		Session: in.Session, Manager: in.Manager, Agent: in.Agent, Trigger: trigger,
		Scope: scope, Role: role, Generation: HandoffBindingGeneration(rootID, in.Session.Key),
		Providers: providers, CursorSeq: cursor, Incremental: incremental,
		Now: time.Now().UTC(),
	})
	return prompt + "\n\n" + renderHandoffPacket(packet)
}

func handoffPromptTrigger(in BuildPromptInput) (HandoffTrigger, bool) {
	if in.Session == nil || in.Manager == nil || strings.TrimSpace(in.Session.Key) == "" {
		return "", false
	}
	if in.IsInitial {
		return HandoffTriggerStartup, true
	}
	if in.JustCompacted {
		return HandoffTriggerCompact, true
	}
	if switchReadLines(in) > 0 {
		return HandoffTriggerSwitch, true
	}
	return "", false
}

func handoffPromptCursor(in BuildPromptInput) int {
	seen := 0
	if in.AgentCtxSeq != nil {
		seen = *in.AgentCtxSeq
	} else if in.Session != nil {
		seen = in.Session.AgentCtxSeq[strings.TrimSpace(in.Agent)]
	}
	return lastSeenExchangeSeq(in.Session.Exchanges, seen)
}

func (s *Service) buildHandoffPacket(ctx context.Context, in handoffBuildInput) HandoffPacket {
	scope := in.Scope
	if in.Manager != nil {
		if strings.TrimSpace(scope.RootID) == "" {
			scope.RootID = in.Manager.Root().ID
		}
	}
	if in.Session != nil {
		if strings.TrimSpace(scope.SessionKey) == "" {
			scope.SessionKey = in.Session.Key
		}
		if strings.TrimSpace(scope.TaskID) == "" {
			scope.TaskID = strings.TrimSpace(in.Session.TaskID)
		}
	}
	if strings.TrimSpace(scope.OwnerRef) == "" {
		scope.OwnerRef = handoffDefaultOwnerRef(in.Role, in.Session)
	}
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	packet := HandoffPacket{
		Trigger: in.Trigger, Role: in.Role, Scope: scope, Agent: strings.TrimSpace(in.Agent),
		Generation: in.Generation,
	}
	missing := func(kind, detail string) {
		packet.MissingEvidence = append(packet.MissingEvidence, HandoffMissingEvidence{Kind: kind, Detail: detail})
	}
	packet.Facts = append(packet.Facts, HandoffFactLine{
		Kind: "identity",
		Text: "identity: role=" + string(in.Role) + " root_id=" + scope.RootID +
			" project_id=" + scope.ProjectID + " session_key=" + scope.SessionKey +
			" task_id=" + scope.TaskID + " owner_ref=" + scope.OwnerRef +
			" agent=" + strings.TrimSpace(in.Agent) + " binding_generation=" + int64Text(in.Generation),
	})
	packet.Facts = append(packet.Facts, HandoffFactLine{
		Kind: "current_message",
		Text: "current_message: delivered separately as this turn's user message; not repeated in history",
	})

	// 1) 读会话块流（正文唯一来源）。任何读取失败都显式记为缺失证据，不用游标冒充已加载。
	var resolved []session.Block
	historyOK := false
	if in.Manager != nil && in.Session != nil && strings.TrimSpace(in.Session.Key) != "" {
		blocks, err := in.Manager.ReadResolvedBlocks(ctx, in.Session.Key)
		if err != nil {
			missing("history_unavailable", "read blocks: "+err.Error())
		} else if blocksPath := in.Manager.BlocksLogAbsolutePath(in.Session.Key); !handoffPathExists(blocksPath) && len(blocks) == 0 {
			missing("history_unavailable", "block history file is missing and no loaded blocks were returned")
		} else {
			resolved = blocks
			historyOK = true
		}
	} else {
		missing("history_unavailable", "session manager unavailable")
	}
	roleBySeq := map[int]string{}
	timeBySeq := map[int]time.Time{}
	var exchanges []session.Exchange
	if in.Session != nil {
		exchanges = in.Session.Exchanges
		for _, ex := range exchanges {
			roleBySeq[ex.Seq] = handoffExchangeRole(ex.Role)
			if !ex.Timestamp.IsZero() {
				timeBySeq[ex.Seq] = ex.Timestamp
			}
		}
	}

	var body []session.Block
	reasoningExcluded, toolExcluded := 0, 0
	for _, block := range resolved {
		switch block.Type {
		case session.BlockTypeReasoning:
			reasoningExcluded++
		case session.BlockTypeToolCall:
			toolExcluded++
		case session.BlockTypeText, session.BlockTypeSteer:
			if strings.TrimSpace(block.Text) == "" || strings.TrimSpace(block.SubagentType) != "" {
				continue
			}
			body = append(body, block)
		}
	}
	packet.HistoryIndex = HandoffHistoryIndex{
		TotalBodyBlocks: len(body), TotalBlocks: len(resolved),
		ReasoningExcluded: reasoningExcluded, ToolBlocksExcluded: toolExcluded,
	}
	if len(body) > 0 {
		packet.HistoryIndex.EarliestSeq = body[0].Seq
		packet.HistoryIndex.LatestSeq = body[len(body)-1].Seq
	}
	if historyOK && in.Manager != nil && in.Session != nil {
		packet.HistoryIndex.BlocksLogPath = handoffExistingSlashPath(in.Manager.BlocksLogAbsolutePath(in.Session.Key))
		packet.HistoryIndex.ExchangeLogPath = handoffExistingSlashPath(in.Manager.ExchangeLogAbsolutePath(in.Session.Key))
	}

	// 2) 早期禁令必须跨切换/压缩/重建线程保持有效：扫描全部正文（不只最近 200 块），
	// 只把命中的约束写进权威事实，不把全量历史重新灌给模型。
	for _, block := range body {
		if handoffRoleForSeq(roleBySeq, block.Seq) != "user" || !handoffIsProhibition(block.Text) {
			continue
		}
		provenance := "history"
		if block.SteerStatus == "sent" {
			provenance = "history delivery=handed_to_claude_sdk_unconfirmed"
		} else if block.SteerStatus == "agy_sent" {
			provenance = "history delivery=handed_to_agy_unconfirmed"
		}
		packet.Facts = append(packet.Facts, HandoffFactLine{
			Kind: "constraint",
			Text: "constraint: seq=" + intText(block.Seq) + " role=user provenance=" + provenance + " text=" + sanitizeHandoffText(block.Text),
		})
	}

	// 3) 近期原文：有游标且可达原生线程时只补未见块；否则取最近 200 个正文块。
	loaded := selectHandoffRecent(body, in.CursorSeq, in.Incremental && !in.ForceFullRecent)
	packet.Recent = make([]HandoffRecentBlock, 0, len(loaded))
	for _, block := range loaded {
		text := block.Text
		if block.SteerQueueID != "" {
			if block.SteerStatus == "sent" {
				text = "[handed to Claude SDK; delivery unconfirmed] " + text
			} else if block.SteerStatus == "agy_sent" {
				text = "[handed to AGY; delivery unconfirmed] " + text
			} else {
				text = "[confirmed in-turn addition] " + text
			}
		}
		packet.Recent = append(packet.Recent, HandoffRecentBlock{
			Seq: block.Seq, Pos: block.Pos,
			Role:                handoffRoleForSeq(roleBySeq, block.Seq),
			Text:                clipHandoffText(sanitizeHandoffText(text), handoffMaxBlockRunes),
			ArrivedDuringSwitch: in.FenceSeq > 0 && block.Seq > in.FenceSeq,
		})
	}
	historyIndex := buildHandoffIndex(body, roleBySeq, timeBySeq, now, packet.HistoryIndex)
	packet.HistoryIndex = historyIndex

	// 4) 未处理消息（2b 窄接口）。
	if in.Providers.Messages == nil {
		missing("unprocessed_messages_unavailable", "message source not wired (2b integration pending)")
	} else if res, err := in.Providers.Messages.ListUnprocessedMessages(ctx, scope); err != nil {
		missing("unprocessed_messages_unavailable", "list unprocessed messages: "+err.Error())
	} else if !res.Available {
		detail := strings.TrimSpace(res.Detail)
		if detail == "" {
			detail = "message source unavailable"
		}
		missing("unprocessed_messages_unavailable", detail)
	} else {
		for _, msg := range res.Messages {
			if msg.Processed {
				continue
			}
			msg.Body = clipHandoffText(sanitizeHandoffText(msg.Body), handoffMaxBlockRunes)
			packet.UnprocessedMessages = append(packet.UnprocessedMessages, msg)
		}
	}

	// 5) 权威事实源（3b/3d 窄接口）与等待（4a）：等待只按逻辑 OwnerRef 归属。
	if in.Providers.Facts != nil {
		if res, err := in.Providers.Facts.ListFacts(ctx, scope); err != nil {
			missing("authoritative_facts_unavailable", "list facts: "+err.Error())
		} else if res.Available {
			for _, fact := range res.Facts {
				key := strings.TrimSpace(fact.Key)
				if key == "" {
					continue
				}
				packet.Facts = append(packet.Facts, HandoffFactLine{
					Kind: "fact",
					Text: "fact[" + key + "]: " + sanitizeHandoffText(fact.Value) + " source=" + fact.Source,
				})
			}
		}
	}
	appendHandoffWaits(ctx, &packet, in, missing)
	packet.Facts = append(packet.Facts, in.RebindFacts...)
	if in.QuotaExhausted {
		packet.Facts = append(packet.Facts, HandoffFactLine{
			Kind: "quota",
			Text: "quota: exhausted — preserve the scene and supervision; do not switch harness, downgrade, or pay automatically without authorization",
		})
		missing("quota_exhausted", handoffQuotaNotice)
	}

	// 6) 附件引用只带引用与可达性，不复制文件内容；缺失文件显式标记。
	appendHandoffAttachments(ctx, &packet, in, missing)
	packet.MissingEvidence = append(packet.MissingEvidence, in.ExtraMissing...)

	packet.ReadStats = HandoffReadStats{
		Trigger: in.Trigger, Incremental: in.Incremental && !in.ForceFullRecent && in.CursorSeq > 0,
		CursorSeq: in.CursorSeq, FenceSeq: in.FenceSeq,
		TotalBodyBlocks: len(body), LoadedBlocks: len(loaded),
		SkippedBlocks:     len(body) - len(loaded),
		ReasoningExcluded: reasoningExcluded, ToolBlocksExcluded: toolExcluded,
		HistoryIndexEntries: len(historyIndex.Entries),
	}
	return packet
}

func selectHandoffRecent(body []session.Block, cursorSeq int, incremental bool) []session.Block {
	if incremental {
		unseen := make([]session.Block, 0, len(body))
		for _, block := range body {
			if block.Seq > cursorSeq || block.Seq == cursorSeq && block.SteerQueueID != "" {
				unseen = append(unseen, block)
			}
		}
		if len(unseen) > handoffMaxRecentBlocks {
			unseen = unseen[len(unseen)-handoffMaxRecentBlocks:]
		}
		return unseen
	}
	if len(body) > handoffMaxRecentBlocks {
		return body[len(body)-handoffMaxRecentBlocks:]
	}
	return body
}

func buildHandoffIndex(body []session.Block, roleBySeq map[int]string, timeBySeq map[int]time.Time, now time.Time, idx HandoffHistoryIndex) HandoffHistoryIndex {
	type bucket struct {
		seq    int
		role   string
		blocks int
		text   string
		at     time.Time
	}
	var buckets []bucket
	for _, block := range body {
		if len(buckets) == 0 || buckets[len(buckets)-1].seq != block.Seq {
			at := timeBySeq[block.Seq]
			if at.IsZero() {
				at = now
			}
			buckets = append(buckets, bucket{
				seq: block.Seq, role: handoffRoleForSeq(roleBySeq, block.Seq),
				blocks: 1, text: block.Text, at: at,
			})
			continue
		}
		buckets[len(buckets)-1].blocks++
	}
	if len(buckets) > handoffMaxIndexEntries {
		buckets = buckets[len(buckets)-handoffMaxIndexEntries:]
	}
	for _, b := range buckets {
		idx.Entries = append(idx.Entries, HandoffIndexEntry{
			Seq: b.seq, Role: b.role, Blocks: b.blocks,
			Preview:   clipHandoffText(sanitizeHandoffText(b.text), handoffMaxPreviewRunes),
			Timestamp: b.at,
		})
	}
	return idx
}

func appendHandoffWaits(ctx context.Context, packet *HandoffPacket, in handoffBuildInput, missing func(kind, detail string)) {
	if in.Providers.Waits == nil {
		missing("wait_source_unavailable", "wait source not wired; logical responsibility waits are unknown")
		return
	}
	res, err := in.Providers.Waits.ListActiveWaits(ctx, packet.Scope.RootID, packet.Scope.OwnerRef)
	if err != nil {
		missing("wait_source_unavailable", "list waits: "+err.Error())
		return
	}
	if !res.Available {
		detail := strings.TrimSpace(res.Detail)
		if detail == "" {
			detail = "wait source unavailable"
		}
		missing("wait_source_unavailable", detail)
		return
	}
	for _, wait := range res.Waits {
		if strings.TrimSpace(wait.OwnerRef) == "" {
			wait.OwnerRef = packet.Scope.OwnerRef
		}
		packet.Facts = append(packet.Facts, HandoffFactLine{
			Kind: "wait",
			Text: "wait: wait_id=" + wait.WaitID + " owner_ref=" + wait.OwnerRef +
				" status=" + wait.Status + " paused=" + boolString(wait.Paused) +
				" run_id=" + wait.RunID + " (follows logical responsibility, not the old thread)",
		})
	}
}

func appendHandoffAttachments(ctx context.Context, packet *HandoffPacket, in handoffBuildInput, missing func(kind, detail string)) {
	seen := map[string]bool{}
	add := func(rawPath, label string) {
		rawPath = strings.TrimSpace(rawPath)
		if rawPath == "" {
			return
		}
		resolved := rawPath
		if !filepath.IsAbs(resolved) && in.Session != nil && strings.TrimSpace(in.Session.WorkDir) != "" {
			resolved = filepath.Join(in.Session.WorkDir, resolved)
		}
		if seen[resolved] {
			return
		}
		seen[resolved] = true
		status := "missing"
		if _, err := os.Stat(resolved); err == nil {
			status = "present"
		} else {
			missing("attachment_missing", "attachment not found: "+resolved)
		}
		if label == "" {
			label = filepath.Base(resolved)
		}
		packet.Attachments = append(packet.Attachments, HandoffAttachmentStatus{
			Path: resolved, Label: label, Status: status,
		})
	}
	if in.Session != nil {
		for _, file := range in.Session.RelatedFiles {
			label := strings.TrimSpace(file.Relation)
			if label == "" {
				label = filepath.Base(file.Path)
			}
			add(file.Path, label)
		}
	}
	if in.Providers.Attachments == nil {
		return
	}
	res, err := in.Providers.Attachments.ListAttachments(ctx, packet.Scope)
	if err != nil {
		missing("attachment_source_unavailable", "list attachments: "+err.Error())
		return
	}
	if !res.Available {
		detail := strings.TrimSpace(res.Detail)
		if detail == "" {
			detail = "attachment source unavailable"
		}
		missing("attachment_source_unavailable", detail)
		return
	}
	for _, att := range res.Attachments {
		add(att.Path, att.Label)
	}
}
