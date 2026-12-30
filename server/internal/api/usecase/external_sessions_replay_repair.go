package usecase

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"

	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/session"
)

// repairPollutedReplayTail only fills the final missing body when the entire
// polluted tail is an unambiguous, ordered copy of this exact replay.
func repairPollutedReplayTail(ctx context.Context, manager *session.Manager, rootID, key, agent string, binding session.AgentBinding, saved []byte, imported agenttypes.ImportedExternalSession) (bool, error) {
	if strings.TrimSpace(binding.AgentSessionID) == "" || strings.TrimSpace(imported.AgentSessionID) != strings.TrimSpace(binding.AgentSessionID) || SessionTurnActive(rootID, key) {
		return false, nil
	}
	current, err := manager.Get(ctx, key, 0)
	if err != nil {
		return false, err
	}
	if !session.SessionIsLiveOwned(current.Exchanges) || !sameRepairSnapshot(current.Exchanges, saved) {
		return false, nil
	}
	latestBinding, err := manager.FindAgentBinding(ctx, key, agent)
	if err != nil {
		return false, err
	}
	if latestBinding == nil || *latestBinding != binding {
		return false, nil
	}
	matched, err := matchReplayTailWithHistory(ctx, manager, current, imported.Exchanges)
	if err != nil || len(matched) == 0 {
		return false, err
	}
	lastUser := -1
	for i := range current.Exchanges {
		if current.Exchanges[i].Role == "user" {
			lastUser = i
		}
	}
	if lastUser < 0 || current.Exchanges[lastUser].Source != session.ExchangeSourceLive {
		return false, nil
	}
	tail := current.Exchanges[lastUser+1:]
	var replay []agenttypes.ImportedExchange
	for _, row := range imported.Exchanges {
		switch strings.TrimSpace(row.Role) {
		case "agent":
			replay = append(replay, row)
		case "user":
		default:
			return false, nil
		}
	}
	if len(tail) < 2 || len(tail) != len(replay) || tail[len(tail)-1].Source != session.ExchangeSourceImport {
		return false, nil
	}
	seqs := make(map[int]bool, len(current.Exchanges))
	for _, ex := range current.Exchanges {
		seqs[ex.Seq] = true
	}
	ids := map[string]int{}
	storedIDs := map[string]int{}
	for _, ex := range current.Exchanges {
		if ex.Role == "agent" {
			if id := strings.TrimSpace(ex.AgentID); id != "" {
				storedIDs[id]++
			}
		}
	}
	for i, ex := range tail {
		if ex.Role != "agent" || (i > 0 && ex.Source != session.ExchangeSourceImport) || !strings.EqualFold(strings.TrimSpace(ex.Agent), agent) || strings.TrimSpace(ex.LegacyContent) != "" {
			return false, nil
		}
		seqs[ex.Seq] = true
		if id := strings.TrimSpace(replay[i].NativeID); id != "" {
			ids[id]++
		}
	}
	window, err := manager.GetBlocksWindowSnapshot(ctx, key, seqs)
	if err != nil {
		return false, err
	}
	bySeq := map[int][]session.Block{}
	for _, b := range window.Blocks {
		bySeq[b.Seq] = append(bySeq[b.Seq], b)
	}
	fingerprints := map[string]int{}
	for i, row := range replay {
		ex := tail[i]
		id := strings.TrimSpace(row.NativeID)
		storedID := strings.TrimSpace(ex.AgentID)
		if (id != "" && (ids[id] != 1 || (storedID != "" && id != storedID))) || (storedID != "" && storedIDs[storedID] != 1) || (i > 0 && (id == "") != (storedID == "")) {
			return false, nil
		}
		for _, aux := range row.Aux {
			if aux.ToolCall != nil || aux.Plan != nil || strings.TrimSpace(aux.Thought) == "" {
				return false, nil
			}
		}
		expected := session.BuildTurnBlocks(ex.Seq, turnBlockStep, ex.MindFSID, row.Content, importedExchangeAux(ex.Seq, row))
		actual := bySeq[ex.Seq]
		if len(actual) == 0 || len(expected) == 0 {
			return false, nil
		}
		for _, b := range actual {
			if (b.Type != session.BlockTypeText && b.Type != session.BlockTypeReasoning) || b.ParentToolUseID != "" || b.TaskID != "" || b.SubagentType != "" || b.SteerQueueID != "" {
				return false, nil
			}
		}
		fingerprint := ""
		for _, b := range expected {
			fingerprint += string(b.Type) + "\x00" + b.Text + "\x00"
		}
		fingerprints[fingerprint]++
		if fingerprints[fingerprint] != 1 {
			return false, nil
		}
		if i < len(tail)-1 {
			hasText := false
			for _, b := range actual {
				if b.Type == session.BlockTypeText && strings.TrimSpace(b.Text) != "" {
					hasText = true
				}
			}
			if !hasText || !sameRepairBlocks(actual, expected) {
				return false, nil
			}
			continue
		}
		var thought []session.Block
		var text []session.Block
		seenText := false
		for _, b := range expected {
			if b.Type == session.BlockTypeText {
				seenText = true
				text = append(text, b)
			} else if b.Type == session.BlockTypeReasoning {
				if seenText {
					return false, nil
				}
				thought = append(thought, b)
			} else {
				return false, nil
			}
		}
		for _, b := range window.Blocks {
			if b.Type == session.BlockTypeText && strings.TrimSpace(row.Content) != "" && strings.Contains(b.Text, row.Content) {
				return false, nil
			}
		}
		if len(text) == 0 || len(thought) == 0 || !sameRepairBlocks(actual, thought) {
			return false, nil
		}
		// IDs must agree uniquely, or the exact nonempty reasoning must itself be unique.
		if id != "" || storedID != "" {
			if id == "" || storedID == "" || id != storedID {
				return false, nil
			}
		} else {
			for j := 0; j < i; j++ {
				if sameRepairThoughts(bySeq[tail[j].Seq], thought) {
					return false, nil
				}
			}
		}
		maxPos := -1
		for _, b := range actual {
			if b.Pos > maxPos {
				maxPos = b.Pos
			}
		}
		for j := range text {
			text[j].Pos = maxPos + 1 + j
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}
		latest, err := manager.Get(ctx, key, 0)
		if err != nil {
			return false, err
		}
		check, err := manager.FindAgentBinding(ctx, key, agent)
		if err != nil {
			return false, err
		}
		if check == nil || *check != binding || !sameRepairSnapshot(latest.Exchanges, saved) || SessionTurnActive(rootID, key) {
			return false, nil
		}
		return manager.AppendBackfillIfUnchanged(ctx, window, text)
	}
	return false, nil
}

func sameRepairBlocks(a, b []session.Block) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Type != b[i].Type || a[i].Text != b[i].Text {
			return false
		}
	}
	return true
}
func sameRepairThoughts(blocks, thought []session.Block) bool {
	var found []session.Block
	for _, b := range blocks {
		if b.Type == session.BlockTypeReasoning {
			found = append(found, b)
		}
	}
	return sameRepairBlocks(found, thought)
}

func sameRepairSnapshot(exchanges []session.Exchange, saved []byte) bool {
	raw, err := json.Marshal(exchanges)
	return err == nil && bytes.Equal(raw, saved)
}
