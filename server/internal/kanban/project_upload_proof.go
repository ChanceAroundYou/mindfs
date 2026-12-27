package kanban

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Only the server, while it can still read a file under the original shared
// upload directory, can make an absolute reference portable. Caller-provided
// attachments_json is not a record of the directory that accepted the upload.
type uploadProof struct {
	Prefix  string         `json:"prefix"`
	Digests map[int]string `json:"digests"`
}

func uploadDigest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

// Snapshot only new messages, outside the task database transaction. Stop
// starting reads after the time budget. A slow file read can still finish.
func (store *TaskStore) newUploadProof(ctx context.Context, c ProjectContext, body, clientID, replyID string) (*uploadProof, error) {
	prefix := uploadPrefix(store.root)
	if prefix == "" || !strings.Contains(body, "[file: "+prefix) {
		return nil, nil
	}
	var prior bool
	err := store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_dialog_messages
 WHERE root_id=? AND project_id=? AND context_key=? AND ((client_message_id=? AND client_message_id<>'') OR (reply_id=? AND reply_id<>'')))`,
		c.RootID, c.ProjectID, c.ContextKey, clientID, replyID).Scan(&prior)
	if err != nil || prior {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return store.captureUploadProof(ctx, body, nil), nil
}

// With an independent snapshot, require every absolute reference to match.
// Inbound messages may record partial evidence under a shared byte budget.
func (store *TaskStore) captureUploadProof(ctx context.Context, body string, expected map[int]string) *uploadProof {
	prefix := uploadPrefix(store.root)
	remaining := 2 * projectMediaLimit
	proof := &uploadProof{Prefix: prefix, Digests: make(map[int]string)}
	for _, item := range parseWorkspaceUploads(body, prefix) {
		if !item.absolute {
			continue
		}
		if ctx.Err() != nil || remaining <= 0 {
			break
		}
		data, err := readProjectMediaBounded(store.root.SharedMetaDir(), strings.TrimPrefix(item.Path, ".mindfs/"), remaining)
		if err != nil {
			if expected != nil {
				return nil
			}
			continue
		}
		digest := uploadDigest(data)
		if expected == nil {
			remaining -= len(data)
		} else if expected[item.Order] != digest {
			return nil
		}
		proof.Digests[item.Order] = digest
	}
	if len(proof.Digests) == 0 || (expected != nil && len(proof.Digests) != len(expected)) {
		return nil
	}
	return proof
}

func saveUploadProof(ctx context.Context, tx *sql.Tx, c ProjectContext, id, body string, p *uploadProof) error {
	if p == nil {
		return nil
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO project_upload_proofs
 (message_id,root_id,project_id,node_id,root_instance,revision,owner_id,body_digest,proof_json)
 VALUES(?,?,?,?,?,?,?,?,?)`,
		id, c.RootID, c.ProjectID, c.NodeID, c.RootInstance, c.Revision, c.OwnerID, uploadDigest([]byte(body)), string(raw))
	return err
}

// BindLegacyUploadSnapshot is for a trusted offline importer on the source.
// Expected digests come from an independent retained copy, never the message
// or the current directory listing. A mismatch must not pin the wrong bytes.
func (store *TaskStore) BindLegacyUploadSnapshot(ctx context.Context, c ProjectContext, id string, expected map[int]string) error {
	if c.ContextKey != ProjectMainContextKey || c.TaskID != "" || c.RootID != store.root.ID || len(expected) == 0 {
		return ErrProjectInboxTargetMismatch
	}
	if err := ensureProjectDialogSchema(ctx, store.db); err != nil {
		return err
	}
	const q = `SELECT m.body FROM project_dialog_messages m
 JOIN project_inbox_messages i ON i.request_id='dialog:'||m.id
 WHERE m.id=? AND m.root_id=? AND m.project_id=? AND m.context_key=? AND m.owner_id=? AND m.origin=?
 AND m.source='workspace' AND m.timeline='project-main' AND i.root_id=m.root_id AND i.project_id=m.project_id
 AND i.task_id='' AND i.body=m.body AND i.session_key=? AND i.binding_version=? AND i.state IN ('consumed','processed')`
	args := []any{id, c.RootID, c.ProjectID, c.ContextKey, c.OwnerID, ProjectDialogOriginUser, c.SessionKey, c.Revision}
	var body string
	if err := store.db.QueryRowContext(ctx, q, args...).Scan(&body); err != nil {
		return err
	}
	p := store.captureUploadProof(ctx, body, expected)
	if err := ctx.Err(); err != nil {
		return err
	}
	if p == nil {
		return ErrProjectInboxConflict
	}
	return store.ProjectInbox().runTx(ctx, func(tx *sql.Tx) error {
		current, ok, err := lookupProjectContext(ctx, tx, c.RootID, c.ProjectID, c.ContextKey)
		if err != nil {
			return err
		}
		if !ok || current != c {
			return ErrProjectInboxTargetMismatch
		}
		var verified string
		if err = tx.QueryRowContext(ctx, q, args...).Scan(&verified); err != nil {
			return err
		}
		if verified != body {
			return ErrProjectInboxConflict
		}
		var raw string
		digest := uploadDigest([]byte(body))
		err = tx.QueryRowContext(ctx, `SELECT proof_json FROM project_upload_proofs WHERE message_id=? AND root_id=? AND project_id=? AND node_id=? AND root_instance=? AND revision=? AND owner_id=? AND body_digest=?`, id, c.RootID, c.ProjectID, c.NodeID, c.RootInstance, c.Revision, c.OwnerID, digest).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return saveUploadProof(ctx, tx, c, id, body, p)
		}
		if err != nil {
			return err
		}
		old, err := decodeUploadProof(body, raw, digest)
		if err != nil || old.Prefix != p.Prefix {
			return ErrProjectInboxConflict
		}
		for n, hash := range old.Digests {
			if hash == "" || p.Digests[n] != hash {
				return ErrProjectInboxConflict
			}
		}
		if len(old.Digests) == len(p.Digests) {
			return nil
		}
		updated, err := json.Marshal(p)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE project_upload_proofs SET proof_json=? WHERE message_id=?`, string(updated), id)
		return err
	})
}

func decodeUploadProof(body, raw, digest string) (uploadProof, error) {
	var p uploadProof
	if digest != uploadDigest([]byte(body)) || json.Unmarshal([]byte(raw), &p) != nil || p.Prefix == "" || len(p.Digests) == 0 {
		return p, errors.New("ATTACHMENT_HISTORY_UNAVAILABLE")
	}
	return p, nil
}
