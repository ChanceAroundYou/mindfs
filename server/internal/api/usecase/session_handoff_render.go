package usecase

import (
	"strings"
	"time"
)

func renderHandoffPacket(p HandoffPacket) string {
	var b strings.Builder
	b.WriteString("[MINDHANDOFF]\n")
	b.WriteString("trigger: " + string(p.Trigger) + "\n")
	b.WriteString("role: " + string(p.Role) + "\n")
	b.WriteString("agent: " + p.Agent + "\n")
	b.WriteString("generation: " + int64Text(p.Generation) + "\n")
	b.WriteString("current_message: delivered separately as this turn's user message; not repeated in history\n")

	writeHandoffFacts(&b, p.Facts)
	writeHandoffMessages(&b, p.UnprocessedMessages)
	writeHandoffRecent(&b, p.Recent)
	writeHandoffHistory(&b, p.HistoryIndex, p.ReadStats)
	writeHandoffAttachments(&b, p.Attachments)
	writeHandoffMissing(&b, p.MissingEvidence)
	b.WriteString("[/MINDHANDOFF]")
	return b.String()
}

func writeHandoffFacts(b *strings.Builder, facts []HandoffFactLine) {
	b.WriteString("[authoritative_facts]\n")
	if len(facts) == 0 {
		b.WriteString("(none)\n")
	}
	for _, fact := range facts {
		b.WriteString("- " + fact.Text + "\n")
	}
}

func writeHandoffMessages(b *strings.Builder, messages []HandoffMessage) {
	b.WriteString("[unprocessed_messages]\n")
	if len(messages) == 0 {
		b.WriteString("(none)\n")
	}
	for _, msg := range messages {
		b.WriteString("- id=" + msg.ID + " source=" + msg.Source + " processed=" + boolString(msg.Processed) + " body=" + msg.Body + "\n")
	}
}

func writeHandoffRecent(b *strings.Builder, recent []HandoffRecentBlock) {
	b.WriteString("[recent_context]\n")
	if len(recent) == 0 {
		b.WriteString("(none loaded; rely on authoritative facts and history index)\n")
	}
	for _, block := range recent {
		b.WriteString("- seq=" + intText(block.Seq) + " pos=" + intText(block.Pos) +
			" role=" + block.Role + " arrived_during_switch=" + boolString(block.ArrivedDuringSwitch) +
			": " + block.Text + "\n")
	}
}

func writeHandoffHistory(b *strings.Builder, idx HandoffHistoryIndex, stats HandoffReadStats) {
	b.WriteString("[history_index]\n")
	b.WriteString("stats: total_body_blocks=" + intText(idx.TotalBodyBlocks) +
		" loaded_blocks=" + intText(stats.LoadedBlocks) +
		" skipped_blocks=" + intText(stats.SkippedBlocks) +
		" reasoning_excluded=" + intText(idx.ReasoningExcluded) +
		" tool_blocks_excluded=" + intText(idx.ToolBlocksExcluded) +
		" incremental=" + boolString(stats.Incremental) + "\n")
	b.WriteString("read: total_blocks=" + intText(idx.TotalBlocks) +
		" cursor_seq=" + intText(stats.CursorSeq) +
		" fence_seq=" + intText(stats.FenceSeq) +
		" extra_model_calls=" + intText(stats.ExtraModelCalls) +
		" seq_range=" + intText(idx.EarliestSeq) + ".." + intText(idx.LatestSeq) + "\n")
	if idx.BlocksLogPath != "" {
		b.WriteString("blocks_log: " + idx.BlocksLogPath + "\n")
	}
	if idx.ExchangeLogPath != "" {
		b.WriteString("session_log: " + idx.ExchangeLogPath + "\n")
	}
	for _, entry := range idx.Entries {
		stamp := ""
		if !entry.Timestamp.IsZero() {
			stamp = entry.Timestamp.UTC().Format(time.RFC3339)
		}
		b.WriteString("turn: seq=" + intText(entry.Seq) + " role=" + entry.Role +
			" blocks=" + intText(entry.Blocks) + " time=" + stamp +
			" preview=" + entry.Preview + "\n")
	}
	b.WriteString("note: cursor only reduces duplicates; loaded recent text below is evidence, not a cursor. " +
		"full history is queryable by time, message, keyword, or task through the logs above and does not need to be reinjected wholesale.\n")
}

func writeHandoffAttachments(b *strings.Builder, attachments []HandoffAttachmentStatus) {
	b.WriteString("[attachments]\n")
	if len(attachments) == 0 {
		b.WriteString("(none)\n")
	}
	for _, att := range attachments {
		b.WriteString("- path=" + att.Path + " label=" + att.Label + " status=" + att.Status + "\n")
	}
}

func writeHandoffMissing(b *strings.Builder, missing []HandoffMissingEvidence) {
	b.WriteString("[missing_evidence]\n")
	if len(missing) == 0 {
		b.WriteString("(none)\n")
	}
	for _, item := range missing {
		b.WriteString("- kind=" + item.Kind + " detail=" + item.Detail + "\n")
	}
}
