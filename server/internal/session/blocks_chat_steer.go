package session

import (
	"errors"
	"strings"
)

// AppendChatSteer appends an acknowledged steer as an independent text block
// on the original user exchange. queueID makes retries idempotent.
func (m *Manager) AppendChatSteer(key string, userSeq int, mindfsID, queueID, content string) error {
	return m.AppendChatSteerAt(key, userSeq, mindfsID, queueID, content, "", "confirmed", "", 0, "")
}

func (m *Manager) AppendChatSteerAt(key string, userSeq int, mindfsID, queueID, content, anchorTool, status, anchorKind string, anchorOffset int, timestamp string) error {
	key = strings.TrimSpace(key)
	mindfsID = strings.TrimSpace(mindfsID)
	queueID = strings.TrimSpace(queueID)
	if key == "" || userSeq <= 0 || mindfsID == "" || queueID == "" || content == "" {
		return errors.New("chat steer identity and content required")
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	sess, err := m.getSessionUnsafe(key, 0)
	if err != nil {
		return err
	}
	var matched bool
	for _, exchange := range sess.Exchanges {
		if exchange.Seq != userSeq {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(exchange.Role), "user") || exchange.MindFSID != mindfsID {
			return errors.New("chat steer target identity mismatch")
		}
		matched = true
		break
	}
	if !matched {
		return errors.New("chat steer user exchange not found")
	}

	path, err := m.blocksPath(key)
	if err != nil {
		return err
	}
	raw, ok := m.readBlocksWindowTail(path, userSeq)
	if !ok {
		return errors.New("cannot read target chat steer blocks")
	}
	pos := -1
	foundUserBlock := false
	for _, block := range raw {
		if block.Seq != userSeq || block.MindFSID != mindfsID {
			continue
		}
		foundUserBlock = true
		if block.SteerQueueID == queueID {
			if block.Text != content && block.Text != "\n\n"+content {
				return errors.New("chat steer queue id content mismatch")
			}
			return nil
		}
		if block.Pos > pos {
			pos = block.Pos
		}
	}
	if !foundUserBlock {
		return errors.New("chat steer user block not found")
	}
	block := Block{
		Seq: userSeq, Pos: pos + 1, Revision: 1, Type: BlockTypeSteer, Text: content,
		Step: 0, MindFSID: mindfsID, SteerQueueID: queueID, SteerAnchorTool: anchorTool, SteerStatus: status, SteerAnchorKind: anchorKind, SteerAnchorOffset: anchorOffset, SteerTimestamp: timestamp,
	}
	return m.appendBlocksLocked(key, []Block{block})
}
