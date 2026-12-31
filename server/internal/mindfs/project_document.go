package mindfs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"mindfs/server/internal/agent/types"
	"mindfs/server/internal/controlsync/projectref"
)

const projectDocumentTool = "project_edit_document"

type documentChange struct {
	Path    string `json:"path"`
	Version string `json:"version"`
	Old     string `json:"old_text"`
	New     string `json:"new_text"`
}

func editableDocument(name string) bool {
	if types.ValidateWorkerFiles([]string{name}) != nil || routerReadSensitivePath(name) {
		return false
	}
	switch strings.ToLower(path.Base(name)) {
	case "agents.md", "claude.md", "skill.md", "gemini.md":
		return false
	}
	switch strings.ToLower(path.Ext(name)) {
	case ".md", ".txt", ".rst":
		return true
	}
	return false
}

func validDocumentChange(name, version, old, next string) bool {
	if !editableDocument(name) || strings.TrimSpace(next) == "" || old == next || len(old)+len(next) > 256<<10 || strings.ContainsRune(next, 0) {
		return false
	}
	if version == "absent" {
		return old == ""
	}
	return len(version) == 64 && strings.TrimSpace(old) != ""
}

// Only creation or exact edits to documents. No shell, permission edit,
// deletion, Git operation or implicit access to a nested task checkout.
func (e *routerToolEnv) projectEditDocument(turn *ProjectContextTurn) RouterToolSpec {
	text := map[string]any{"type": "string", "minLength": 1}
	return RouterToolSpec{Name: projectDocumentTool, Action: projectDocumentTool, Object: RouterToolTask, Class: RouterToolWrite, Mutability: RouterToolMutable,
		Description: "按 router_read_file 的 version 在本项目已有 md、txt 或 rst 文档替换唯一原文。新建时传 version=absent，old_text 为空，不能覆盖现有文件。不得修改指令、凭据或审批。核对返回的版本并重读。冲突先刷新，未知结果禁止重放。",
		InputSchema: objectSchema(map[string]any{"path": text, "version": text, "old_text": map[string]any{"type": "string"}, "new_text": text}, []string{"path", "version", "old_text", "new_text"}),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var change documentChange
			if decodeRouterReadArgs(raw, &change) != nil || len(raw) > 256<<10 || !validDocumentChange(change.Path, change.Version, change.Old, change.New) {
				return "", ErrProjectActionSubmitInvalid
			}
			turn.actionMu.Lock()
			defer turn.actionMu.Unlock()
			target, err := e.routerReadTargetForTurn()
			if err != nil {
				return "", err
			}
			check := func() error {
				if err := turn.ValidateToolCall(ctx, projectDocumentTool); err != nil {
					return err
				}
				if !turn.LiveProjectOwner(ctx) {
					return ErrRouterReadUnauthorized
				}
				current, err := e.routerReadTargetForTurn()
				if err != nil || current.root != target.root || current.auth.ActorID != target.auth.ActorID {
					return ErrRouterReadUnauthorized
				}
				return nil
			}
			if err := check(); err != nil {
				return "", err
			}
			return change.apply(ctx, turn, target, check)
		}}
}

func (c documentChange) apply(ctx context.Context, t *ProjectContextTurn, target *routerReadTarget, check func() error) (string, error) {
	return c.applyTarget(ctx, t.holder.taskStore(), t.holder.service, t.Ref, target, target.auth.ActorID, t.TurnID, "", check, check, func(id string, publish func() error) error {
		return publishProjectDocument(ctx, t.holder.taskStore(), t, id, publish)
	})
}

func (c documentChange) applyTarget(ctx context.Context, store *TaskStore, svc *Service, ref projectref.ProjectRef, target *routerReadTarget, actor, turn, requestID string, check, accept func() error, publishTarget func(string, func() error) error) (string, error) {
	// Share the exclusive gate with execution nodes, including parallel shared writers.
	lock, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	release, err := svc.AcquireNodeWriter(lock, target.root, "")
	if err != nil {
		return "", err
	}
	defer release()
	payload, err := jsonMarshal(map[string]string{"actor": actor, "turn": turn, "path": c.Path, "before": c.Version, "original": projectPayloadHash(c.Old), "replacement": projectPayloadHash(c.New)})
	if err != nil {
		return "", err
	}
	hash := projectPayloadHash(payload)
	id := "document:" + projectPayloadHash(ref.ProjectID+"\x00"+ref.RootInstance+"\x00"+hash)
	if requestID != "" {
		id = "document:" + projectPayloadHash(ref.ProjectID+"\x00"+ref.RootInstance+"\x00"+requestID+"\x00"+c.Path)
	}
	if err := check(); err != nil {
		return "", err
	}
	var prior string
	err = store.db.QueryRowContext(ctx, `SELECT receipt_json FROM project_target_receipts WHERE request_id=? AND project_id=? AND node_id=? AND root_id=? AND root_instance=? AND revision=? AND kind=? AND payload_hash=?`, id, ref.ProjectID, ref.NodeID, ref.RootID, ref.RootInstance, ref.Revision, projectDocumentTool, hash).Scan(&prior)
	if err == nil {
		if err := accept(); err != nil {
			return "", err
		}
		if err := check(); err != nil {
			return "", err
		}
		return prior, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	read := func(missing bool) (string, error) {
		resolved, err := target.resolvePath(c.Path, routerReadResolveOptions{requireRegular: true, allowMissingFinal: missing})
		if err != nil {
			return "", err
		}
		if resolved.Rel != c.Path || (resolved.Info != nil && resolved.Info.Mode().Perm()&0111 != 0) {
			return "", ErrProjectActionSubmitInvalid
		}
		if err := checkDocumentRoot(svc, target.root, resolved.Abs); err != nil {
			return "", err
		}
		if missing {
			if resolved.Info != nil {
				return "", ErrProjectActionSubmitConflict
			}
			return "", check()
		}
		return types.ManagedTextFile(ctx, target.root, c.Path, nil, check, nil)
	}
	create := c.Version == "absent"
	write := types.ManagedTextFile
	if create {
		write = types.CreateManagedTextFile
	}
	before, err := read(create)
	if err != nil {
		return "", err
	}
	if !create && (projectPayloadHash(before) != c.Version || strings.Count(before, c.Old) != 1) {
		return "", ErrProjectActionSubmitConflict
	}
	after := c.New
	if !create {
		after = strings.Replace(before, c.Old, c.New, 1)
	}
	for _, text := range []string{before, after} {
		if _, sensitive := redactRouterReadContent(text); sensitive || strings.ContainsRune(text, 0) {
			return "", ErrRouterReadSensitive
		}
	}
	expected := projectPayloadHash(after)
	reply := func(state string) string {
		raw, _ := jsonMarshal(map[string]string{"request_id": id, "state": state, "path": c.Path, "before": c.Version, "expected_version": expected})
		return raw
	}
	// Claim before publication. A crash between the filesystem and SQLite leaves
	// an unknown receipt. No recovery path is allowed to republish it.
	unknown := reply("execution_unknown")
	claimed := false
	_, err = write(ctx, target.root, c.Path, &after, check, func(publish func() error) error {
		current, err := read(create)
		if err != nil {
			return err
		}
		if current != before {
			return ErrProjectActionSubmitConflict
		}
		if err = check(); err != nil {
			return err
		}
		if err = accept(); err != nil {
			return err
		}
		// The source callback can outlive the target grant. Reject a changed
		// binding before claiming a write that has not started.
		if err = check(); err != nil {
			return err
		}
		_, err = store.db.ExecContext(ctx, `INSERT INTO project_target_receipts
 (request_id,project_id,node_id,root_id,root_instance,revision,kind,payload_hash,payload_json,receipt_json,applied_at)
 VALUES(?,?,?,?,?,?,?,?,?,?,?)`, id, ref.ProjectID, ref.NodeID, ref.RootID, ref.RootInstance, ref.Revision, projectDocumentTool, hash, payload, unknown, formatProjectTime(store.now()))
		if err != nil {
			return err
		}
		claimed = true
		if err = check(); err != nil {
			return ErrProjectActionSubmitUnknown
		}
		return publishTarget(id, publish)
	})
	if err != nil {
		if claimed {
			return unknown, nil
		}
		return "", err
	}
	verified, err := read(false)
	if err != nil || verified != after {
		return unknown, nil
	}
	done := reply("verified")
	result, err := store.db.ExecContext(ctx, `UPDATE project_target_receipts SET receipt_json=? WHERE request_id=? AND receipt_json=?`, done, id, unknown)
	if err != nil {
		return unknown, nil
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return unknown, nil
	}
	return done, nil
}

func checkDocumentRoot(s *Service, root, file string) error {
	if s.Roots == nil || !routerReadWithinRoot(root, file) {
		return ErrRouterReadOutOfRoot
	}
	for _, other := range s.Roots.ListRoots() {
		if other.RootPath != "" && !sameRouterReadPath(root, other.RootPath) && routerReadWithinRoot(root, other.RootPath) && routerReadWithinRoot(other.RootPath, file) {
			return ErrRouterReadCrossProject
		}
	}
	for dir := filepath.Dir(file); dir != filepath.Clean(root); dir = filepath.Dir(dir) {
		if filepath.Dir(dir) == dir {
			return ErrRouterReadOutOfRoot
		}
		for _, marker := range []string{".git", ".mindfs"} {
			if _, err := os.Lstat(filepath.Join(dir, marker)); !errors.Is(err, os.ErrNotExist) {
				return ErrRouterReadCrossProject
			}
		}
	}
	return nil
}

// Serialize the rename with StopProjectDialog and explicit stop records. The
// durable claim above survives a crash even if this transaction rolls back.
func publishProjectDocument(ctx context.Context, store *TaskStore, t *ProjectContextTurn, id string, publish func() error) error {
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	b := projectDialogMainBinding(t)
	res, err := tx.ExecContext(ctx, `UPDATE project_target_receipts SET receipt_json=receipt_json
 WHERE request_id=? AND kind=? AND EXISTS(
 SELECT 1 FROM project_inbox_messages i WHERE i.root_id=? AND i.project_id=? AND i.session_key=? AND i.task_id=''
 AND i.binding_version=? AND i.request_id=? AND i.turn_id=i.request_id AND i.state='consumed')
 AND NOT EXISTS(SELECT 1 FROM project_stops WHERE project_id=? AND node_id=? AND root_id=? AND state='confirmed'
 AND action_id IN (?,?, ''))`, id, projectDocumentTool, b.RootID, b.ProjectID, b.SessionKey, b.Revision, t.TurnID, b.ProjectID, b.NodeID, b.RootID, id, t.TurnID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return ErrProjectContextTurnInactive
	}
	current, found, err := lookupProjectContext(ctx, tx, b.RootID, b.ProjectID, b.ContextKey)
	if err != nil || !found || current.Ref != b.Ref || current.OwnerID != b.OwnerID || current.SessionKey != b.SessionKey {
		return ErrProjectContextTurnInactive
	}
	if publish() != nil || tx.Commit() != nil {
		return ErrProjectActionSubmitUnknown
	}
	return nil
}

// A receipt is an observation of an earlier attempt; it never authorises
// another write, even if the file has subsequently changed or disappeared.
func localDocumentReceipt(ctx context.Context, store *TaskStore, ref projectref.ProjectRef, actor, id string) (string, error) {
	if actor == "" || actor == "peer" || !strings.HasPrefix(id, "document:") || len(id) != len("document:")+64 {
		return "", ErrProjectDialogResultInvalid
	}
	var payload, hash, receipt string
	err := store.db.QueryRowContext(ctx, `SELECT payload_json,payload_hash,receipt_json FROM project_target_receipts
 WHERE request_id=? AND project_id=? AND node_id=? AND root_id=? AND root_instance=? AND revision=? AND kind=?`, id, ref.ProjectID, ref.NodeID, ref.RootID, ref.RootInstance, ref.Revision, projectDocumentTool).Scan(&payload, &hash, &receipt)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrProjectDialogResultNotFound
	}
	if err != nil {
		return "", err
	}
	return validateLocalDocumentReceipt(ref, actor, id, payload, hash, receipt)
}

func validateLocalDocumentReceipt(ref projectref.ProjectRef, actor, id, payload, hash, receipt string) (string, error) {
	var input, result map[string]string
	if hash != projectPayloadHash(payload) || id != "document:"+projectPayloadHash(ref.ProjectID+"\x00"+ref.RootInstance+"\x00"+hash) || json.Unmarshal([]byte(payload), &input) != nil || input["actor"] != actor || json.Unmarshal([]byte(receipt), &result) != nil || result["request_id"] != id || result["path"] != input["path"] || result["before"] != input["before"] || (result["state"] != "verified" && result["state"] != "execution_unknown") {
		return "", ErrProjectDialogResultTargetMismatch
	}
	return receipt, nil
}

// The caller might not have received even the request ID. Multiple edits of
// one path in one turn have distinct receipts; never guess which one ran.
func localDocumentReceiptsForMessage(ctx context.Context, store *TaskStore, ref projectref.ProjectRef, actor, message, name string, offset int) (string, error) {
	if offset < 0 || !projectHintID(message) || !editableDocument(name) || actor == "" || actor == "peer" {
		return "", ErrProjectDialogResultInvalid
	}
	rows, err := store.db.QueryContext(ctx, `SELECT request_id,payload_json,payload_hash,receipt_json FROM project_target_receipts
 WHERE project_id=? AND node_id=? AND root_id=? AND root_instance=? AND revision=? AND kind=?
 AND json_extract(payload_json,'$.actor')=? AND json_extract(payload_json,'$.turn')=? AND json_extract(payload_json,'$.path')=?
 ORDER BY applied_at, request_id LIMIT 21 OFFSET ?`, ref.ProjectID, ref.NodeID, ref.RootID, ref.RootInstance, ref.Revision, projectDocumentTool, actor, projectDialogInboxRequestID(message), name, offset)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	items := make([]json.RawMessage, 0, 20)
	more := false
	for rows.Next() {
		if len(items) == 20 {
			more = true
			break
		}
		var id, payload, hash, receipt string
		if err := rows.Scan(&id, &payload, &hash, &receipt); err != nil {
			return "", err
		}
		raw, err := validateLocalDocumentReceipt(ref, actor, id, payload, hash, receipt)
		if err != nil {
			return "", err
		}
		items = append(items, json.RawMessage(raw))
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if len(items) == 0 {
		return "", ErrProjectDialogResultNotFound
	}
	out := map[string]any{"items": items, "truncated": more}
	if more {
		out["next_offset"] = offset + len(items)
	}
	return marshalRouterToolJSON(out)
}
