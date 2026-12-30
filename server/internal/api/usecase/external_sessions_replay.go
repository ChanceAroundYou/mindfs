package usecase

import (
	"context"
	"strings"

	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/session"
)

func sameReplayUser(a, b session.Exchange) bool {
	return a.Seq == b.Seq && a.Role == b.Role && a.MindFSID == b.MindFSID && a.AgentID == b.AgentID && a.Timestamp.Equal(b.Timestamp) && a.LegacyContent == b.LegacyContent
}

// matchReplayTailWithHistory establishes the last user boundary before trusting
// an ACP replay, whose timestamps are generated at read time.
func matchReplayTailWithHistory(ctx context.Context, manager *session.Manager, current *session.Session, rows []agenttypes.ImportedExchange) ([]agenttypes.ImportedExchange, error) {
	var users []session.Exchange
	var replay []int
	for _, ex := range current.Exchanges {
		if ex.Role == "user" {
			users = append(users, ex)
		}
	}
	for i, ex := range rows {
		if strings.TrimSpace(ex.Role) == "user" {
			replay = append(replay, i)
		}
	}
	if len(users) == 0 || len(replay) == 0 {
		return nil, nil
	}
	last := users[len(users)-1]
	lastIndex := replay[len(replay)-1]
	lastID := strings.TrimSpace(rows[lastIndex].NativeID)
	matches := func(id string, user session.Exchange) bool {
		return id != "" && (id == strings.TrimSpace(user.MindFSID) || id == strings.TrimSpace(user.AgentID))
	}
	if lastID != "" {
		count := 0
		for _, i := range replay {
			if matches(strings.TrimSpace(rows[i].NativeID), last) {
				count++
			}
		}
		for _, user := range users[:len(users)-1] {
			if matches(lastID, user) {
				return nil, nil
			}
		}
		if count != 1 || !matches(lastID, last) {
			return nil, nil
		}
		return replayTextTail(rows, lastIndex), nil
	}
	if len(users) != len(replay) {
		return nil, nil
	}
	seqs := make(map[int]bool, len(users))
	for _, user := range users {
		seqs[user.Seq] = true
	}
	blocks, err := manager.GetBlocksWindow(ctx, current.Key, seqs)
	if err != nil {
		return nil, err
	}
	bodies := make(map[int]string, len(users))
	hasBlocks := make(map[int]bool, len(users))
	for _, block := range blocks {
		hasBlocks[block.Seq] = true
		if block.Type == session.BlockTypeText {
			bodies[block.Seq] += block.Text
		}
	}
	seenLast := 0
	lastBody := strings.TrimSpace(rows[lastIndex].Content)
	if lastBody == "" {
		return nil, nil
	}
	for i, user := range users {
		row := rows[replay[i]]
		body := bodies[user.Seq]
		if !hasBlocks[user.Seq] {
			body = user.LegacyContent
		}
		body = strings.TrimSpace(body)
		text := strings.TrimSpace(row.Content)
		if body == "" || text == "" || body != text {
			return nil, nil
		}
		if text == lastBody {
			seenLast++
		}
		id := strings.TrimSpace(row.NativeID)
		if id != "" && !matches(id, user) {
			return nil, nil
		}
		if id != "" {
			for j, other := range users {
				if j != i && matches(id, other) {
					return nil, nil
				}
			}
		}
	}
	if seenLast != 1 {
		return nil, nil
	}
	return replayTextTail(rows, lastIndex), nil
}

func replayTextTail(rows []agenttypes.ImportedExchange, index int) []agenttypes.ImportedExchange {
	for _, row := range rows[index+1:] {
		if strings.TrimSpace(row.Role) == "agent" && strings.TrimSpace(row.Content) != "" {
			return rows[index+1:]
		}
	}
	return nil
}
