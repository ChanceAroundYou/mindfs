package mindfs

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"mindfs/server/internal/controlsync/projectref"
)

// ReadPeerDocumentReceipt returns an existing receipt for the exact source
// request and path. It never inspects or changes the target file.
func (s *Service) ReadPeerDocumentReceipt(ctx context.Context, ref projectref.ProjectRef, request, path string, check func(context.Context) error) (string, error) {
	_, keyErr := hex.DecodeString(strings.TrimPrefix(request, "peer:"))
	if s == nil || check == nil || !strings.HasPrefix(request, "peer:") || len(request) != len("peer:")+64 || keyErr != nil || !editableDocument(path) {
		return "", ErrProjectActionSubmitInvalid
	}
	if err := check(ctx); err != nil {
		return "", err
	}
	main, ok, err := s.ResolveProjectContext(ctx, ref.RootID, ref.ProjectID, ProjectMainContextKey)
	if err != nil || !ok || main.Ref != ref {
		return "", ErrProjectDialogResultTargetMismatch
	}
	store, err := s.taskStore(ref.RootID)
	if err != nil {
		return "", err
	}
	id := "document:" + projectPayloadHash(ref.ProjectID+"\x00"+ref.RootInstance+"\x00"+request+"\x00"+path)
	var payloadJSON, payloadHash, receiptJSON string
	err = store.db.QueryRowContext(ctx, `SELECT payload_json,payload_hash,receipt_json FROM project_target_receipts
 WHERE request_id=? AND project_id=? AND node_id=? AND root_id=? AND root_instance=? AND revision=? AND kind=?`,
		id, ref.ProjectID, ref.NodeID, ref.RootID, ref.RootInstance, ref.Revision, projectDocumentTool).Scan(&payloadJSON, &payloadHash, &receiptJSON)
	if err != nil {
		return "", err
	}
	var payload struct {
		Actor       string `json:"actor"`
		Turn        string `json:"turn"`
		Path        string `json:"path"`
		Before      string `json:"before"`
		Replacement string `json:"replacement"`
	}
	var receipt struct {
		RequestID       string `json:"request_id"`
		State           string `json:"state"`
		Path            string `json:"path"`
		Before          string `json:"before"`
		ExpectedVersion string `json:"expected_version"`
	}
	if projectPayloadHash(payloadJSON) != payloadHash || json.Unmarshal([]byte(payloadJSON), &payload) != nil || json.Unmarshal([]byte(receiptJSON), &receipt) != nil || payload.Actor != "peer" || payload.Turn != request || payload.Path != path || receipt.RequestID != id || receipt.Path != path || receipt.Before != payload.Before || !validProjectDocumentVersion(receipt.ExpectedVersion) || (receipt.State != "verified" && receipt.State != "execution_unknown") {
		return "", errors.New("project document receipt unavailable")
	}
	if err := check(ctx); err != nil {
		return "", err
	}
	current, found, err := s.ResolveProjectContext(ctx, ref.RootID, ref.ProjectID, ProjectMainContextKey)
	if err != nil || !found || current != main {
		return "", ErrProjectDialogResultTargetMismatch
	}
	return receiptJSON, nil
}

func validProjectDocumentVersion(version string) bool {
	if len(version) != 64 {
		return false
	}
	_, err := hex.DecodeString(version)
	return err == nil
}

// ApplyPeerDocument records the original request in the target store. The
// source confirmation is consumed under the writer lock just before claiming
// the operation (or returning an existing receipt).
func (s *Service) ApplyPeerDocument(ctx context.Context, ref projectref.ProjectRef, request string, d ProjectPeerDocument, check, accept func(context.Context) error) (string, error) {
	if s == nil || check == nil || accept == nil || request == "" || (&ProjectPeerWrite{Document: &d, RequestID: request}).Action() == "" {
		return "", ErrProjectActionSubmitInvalid
	}
	root, err := s.Roots.GetRoot(ref.RootID)
	if err != nil {
		return "", err
	}
	store, err := s.taskStore(ref.RootID)
	if err != nil {
		return "", err
	}
	target, err := resolveRouterReadRoot(&RouterReadBoundary{}, RouterReadAuthorization{RootPath: root.RootPath})
	if err != nil {
		return "", err
	}
	localCheck := func() error {
		if err := check(ctx); err != nil {
			return err
		}
		currentRoot, err := s.Roots.GetRoot(ref.RootID)
		if err != nil || !sameRouterReadPath(currentRoot.RootPath, root.RootPath) {
			return ErrProjectContextTurnInactive
		}
		main, ok, err := s.ResolveProjectContext(ctx, ref.RootID, ref.ProjectID, ProjectMainContextKey)
		if err != nil || !ok || main.Ref != ref {
			return ErrProjectContextTurnInactive
		}
		return nil
	}
	change := documentChange{Path: d.Path, Version: d.Version, Old: d.Old, New: d.New}
	return change.applyTarget(ctx, store, s, ref, target, "peer", request, request, localCheck, func() error { return accept(ctx) }, func(id string, publish func() error) error {
		tx, err := store.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		result, err := tx.ExecContext(ctx, `UPDATE project_target_receipts SET receipt_json=receipt_json WHERE request_id=? AND kind=? AND NOT EXISTS (SELECT 1 FROM project_stops WHERE project_id=? AND node_id=? AND root_id=? AND state='confirmed' AND action_id IN (?, ''))`, id, projectDocumentTool, ref.ProjectID, ref.NodeID, ref.RootID, id)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			return ErrProjectContextTurnInactive
		}
		main, ok, err := lookupProjectContext(ctx, tx, ref.RootID, ref.ProjectID, ProjectMainContextKey)
		if err != nil || !ok || main.Ref != ref {
			return ErrProjectContextTurnInactive
		}
		if publish() != nil || tx.Commit() != nil {
			return ErrProjectActionSubmitUnknown
		}
		return nil
	})
}

// ReadLocalPeerDocument uses the ordinary read boundary after the caller binds
// and rechecks both projects. Unredacted documents carry their content version.
func (s *Service) ReadLocalPeerDocument(ctx context.Context, ref projectref.ProjectRef, path string, check func(context.Context) error) ([]byte, error) {
	if s == nil || check == nil || check(ctx) != nil {
		return nil, ErrRouterReadUnauthorized
	}
	root, err := s.Roots.GetRoot(ref.RootID)
	if err != nil {
		return nil, err
	}
	main, ok, err := s.ResolveProjectContext(ctx, ref.RootID, ref.ProjectID, ProjectMainContextKey)
	if err != nil || !ok || main.Ref != ref {
		return nil, ErrRouterReadCrossProject
	}
	if !editableDocument(path) {
		return nil, errors.New("ordinary document path required")
	}
	target, err := resolveRouterReadRoot(&RouterReadBoundary{}, RouterReadAuthorization{RootPath: root.RootPath})
	if err != nil {
		return nil, err
	}
	resolved, err := target.resolvePath(path, routerReadResolveOptions{requireRegular: true})
	if err != nil {
		return nil, err
	}
	if err = checkDocumentRoot(s, target.root, resolved.Abs); err != nil {
		return nil, err
	}
	if resolved.Info.Size() > routerReadFileMaxBytes {
		return nil, errors.New("document exceeds 16384 bytes; continuation unavailable")
	}
	env := &routerToolEnv{projectReadTarget: func() (*routerReadTarget, error) {
		if err := check(ctx); err != nil {
			return nil, err
		}
		return target, nil
	}}
	raw, _ := json.Marshal(map[string]any{"path": path, "max_bytes": routerReadFileMaxBytes})
	result, err := env.readFileTool().Handler(ctx, raw)
	if err != nil {
		return nil, err
	}
	if err = check(ctx); err != nil {
		return nil, err
	}
	currentRoot, rootErr := s.Roots.GetRoot(ref.RootID)
	if rootErr != nil || !sameRouterReadPath(currentRoot.RootPath, root.RootPath) {
		return nil, errors.New("target root changed")
	}
	current, found, err := s.ResolveProjectContext(ctx, ref.RootID, ref.ProjectID, ProjectMainContextKey)
	if err != nil || !found || current != main {
		return nil, errors.New("target project changed")
	}
	var output map[string]any
	if err = json.Unmarshal([]byte(result), &output); err != nil {
		return nil, err
	}
	if truncated, _ := output["truncated"].(bool); truncated {
		return nil, errors.New("document changed or exceeds 16384 bytes; continuation unavailable")
	}
	return json.Marshal(output)
}
