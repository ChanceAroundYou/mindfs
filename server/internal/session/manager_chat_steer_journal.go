package session

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
)

const chatSteerJournalSchema = `CREATE TABLE IF NOT EXISTS session_chat_steers (
 session_key TEXT NOT NULL, queue_id TEXT NOT NULL, content TEXT NOT NULL,
 user_seq INTEGER NOT NULL, mindfs_id TEXT NOT NULL, state TEXT NOT NULL,
 block_offset INTEGER NOT NULL, PRIMARY KEY(session_key, queue_id)
);
CREATE TRIGGER IF NOT EXISTS delete_chat_steers_with_session AFTER DELETE ON sessions
BEGIN DELETE FROM session_chat_steers WHERE session_key = OLD.key; END;`

var ErrChatSteerStoreUnavailable = errors.New("chat steer store unavailable")

var ErrChatSteerConflict = errors.New("chat steer already recorded or pending")

type ChatSteerJournalRecord struct {
	SessionKey, QueueID, Content, MindFSID, State string
	UserSeq                                       int
	BlockOffset                                   int64
}

// BeginChatSteer must succeed before the delivery has any side effects.
func (m *Manager) BeginChatSteer(r ChatSteerJournalRecord) error {
	if strings.TrimSpace(r.SessionKey) == "" || strings.TrimSpace(r.QueueID) == "" || r.Content == "" || r.UserSeq <= 0 || strings.TrimSpace(r.MindFSID) == "" {
		return errors.New("chat steer identity and content required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	db, err := m.ensureSessionMetaDBUnsafe()
	if err != nil {
		return err
	}
	var exists int
	if err = db.QueryRow(`SELECT count(*) FROM sessions WHERE key=?`, r.SessionKey).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		return errSessionNotFound
	}
	path, err := m.blocksPath(r.SessionKey)
	if err != nil {
		return err
	}
	blocks, ok := m.readBlocksWindowTail(path, r.UserSeq)
	if !ok {
		return errors.New("cannot check existing steer history")
	}
	for _, b := range blocks {
		if b.Seq == r.UserSeq && b.MindFSID == r.MindFSID && b.SteerQueueID == r.QueueID {
			return ErrChatSteerConflict
		}
	}
	var offset int64
	f, err := m.root.OpenMetaFile(path)
	if err == nil {
		info, e := f.Stat()
		f.Close()
		if e != nil {
			return e
		}
		offset = info.Size()
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	res, err := db.Exec(`INSERT INTO session_chat_steers(session_key,queue_id,content,user_seq,mindfs_id,state,block_offset) VALUES(?,?,?,?,?,'started',?) ON CONFLICT DO NOTHING`, r.SessionKey, r.QueueID, r.Content, r.UserSeq, r.MindFSID, offset)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrChatSteerConflict
	}
	return nil
}

func (m *Manager) SetChatSteerOutcome(key, id, state string) error {
	if state != "unknown" && state != "record_failed" {
		return errors.New("invalid chat steer outcome")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	db, err := m.ensureSessionMetaDBUnsafe()
	if err != nil {
		return err
	}
	res, err := db.Exec(`UPDATE session_chat_steers SET state=? WHERE session_key=? AND queue_id=?`, state, key, id)
	if err != nil {
		return err
	}
	if n, e := res.RowsAffected(); e != nil {
		return e
	} else if n != 1 {
		return errors.New("steer journal record missing")
	}
	return nil
}

func (m *Manager) ClearChatSteer(key, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	db, err := m.ensureSessionMetaDBUnsafe()
	if err != nil {
		return err
	}
	_, err = db.Exec(`DELETE FROM session_chat_steers WHERE session_key=? AND queue_id=?`, key, id)
	return err
}

// ListChatSteerNotices reconciles only bytes appended since the journal entry.
func (m *Manager) ListChatSteerNotices(key string) ([]ChatSteerJournalRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	db, err := m.ensureSessionMetaDBUnsafe()
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(`SELECT session_key,queue_id,content,user_seq,mindfs_id,state,block_offset FROM session_chat_steers WHERE session_key=? ORDER BY rowid`, key)
	if err != nil {
		return nil, err
	}
	var pending []ChatSteerJournalRecord
	for rows.Next() {
		var r ChatSteerJournalRecord
		if err = rows.Scan(&r.SessionKey, &r.QueueID, &r.Content, &r.UserSeq, &r.MindFSID, &r.State, &r.BlockOffset); err != nil {
			rows.Close()
			return nil, err
		}
		pending = append(pending, r)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	if len(pending) == 0 {
		return nil, nil
	}
	found := make(map[string]bool)
	path, pathErr := m.blocksPath(key)
	if pathErr == nil {
		f, openErr := m.root.OpenMetaFile(path)
		if openErr == nil {
			defer f.Close()
			min := pending[0].BlockOffset
			for _, r := range pending {
				if r.BlockOffset < min {
					min = r.BlockOffset
				}
			}
			stat, statErr := f.Stat()
			if statErr == nil && stat.Size() >= min {
				if _, seekErr := f.Seek(min, io.SeekStart); seekErr == nil {
					dec := json.NewDecoder(bufio.NewReader(f))
					for {
						var b Block
						if err := dec.Decode(&b); err != nil {
							break
						}
						for _, r := range pending {
							if b.Seq == r.UserSeq && b.MindFSID == r.MindFSID && b.SteerQueueID == r.QueueID && (b.Text == r.Content || b.Text == "\n\n"+r.Content) {
								found[r.QueueID] = true
							}
						}
					}
				}
			}
		}
	}
	out := make([]ChatSteerJournalRecord, 0, len(pending))
	for _, r := range pending {
		if found[r.QueueID] {
			if _, err = db.Exec(`DELETE FROM session_chat_steers WHERE session_key=? AND queue_id=?`, key, r.QueueID); err == nil {
				continue
			}
		}
		if r.State == "started" {
			r.State = "unknown"
		}
		out = append(out, r)
	}
	return out, nil
}
