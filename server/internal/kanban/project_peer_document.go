package kanban

import (
	"context"
	"encoding/json"
	"errors"

	"mindfs/server/internal/controlsync/projectref"
)

// ReadLocalPeerDocument uses the ordinary read boundary after the caller binds
// and rechecks both projects. Cross-project reads never issue edit versions.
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
	target, err := resolveRouterReadRoot(&RouterReadBoundary{}, RouterReadAuthorization{RootPath: root.RootPath, TaskID: "peer-read-only"})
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
	delete(output, "version")
	return json.Marshal(output)
}
