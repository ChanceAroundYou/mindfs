package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"

	"mindfs/server/internal/kanban"
)

type workspaceRuntime struct {
	kanban.WorkspacePage
	Activity string                       `json:"activity,omitempty"`
	Status   *projectSessionStatus        `json:"session_status,omitempty"`
	Tools    map[string][]projectToolCall `json:"tools,omitempty"`
}

type workspaceDelta struct {
	Revision string                           `json:"revision"`
	View     *ProjectWorkspace                `json:"view,omitempty"`
	Runtime  *workspaceRuntime                `json:"runtime,omitempty"`
	Changed  map[int]kanban.WorkspaceExchange `json:"changed,omitempty"`
}

func workspaceRevision(value any) (string, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:12]), nil
}

// A revision identifies the metadata, runtime, and every row in the last page,
// in order. The client only reconstructs a delta against that exact snapshot.
func writeWorkspaceDelta(w http.ResponseWriter, v ProjectWorkspace, known string) {
	rows := v.Messages
	runtime := workspaceRuntime{WorkspacePage: v.WorkspacePage, Activity: v.Activity, Status: v.Status, Tools: v.Tools}
	runtime.Messages = nil
	v.WorkspacePage = kanban.WorkspacePage{}
	v.Activity, v.Status, v.Tools = "", nil, nil
	values := []any{v, runtime}
	for _, row := range rows {
		values = append(values, row)
	}
	revisions := make([]string, len(values))
	for i, value := range values {
		revision, err := workspaceRevision(value)
		if err != nil {
			respondError(w, http.StatusInternalServerError, err)
			return
		}
		revisions[i] = revision
	}
	previous := strings.Split(known, ".")
	revision := strings.Join(revisions, ".")
	if revision == known {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	result := workspaceDelta{Revision: revision}
	changed := func(i int) bool {
		return i >= len(previous) || previous[i] != revisions[i]
	}
	if changed(0) {
		result.View = &v
	}
	if changed(1) {
		result.Runtime = &runtime
	}
	knownRows := make(map[string]struct{})
	if len(previous) > 2 {
		for _, revision := range previous[2:] {
			knownRows[revision] = struct{}{}
		}
	}
	for index, row := range rows {
		if _, exists := knownRows[revisions[index+2]]; exists {
			continue
		}
		if result.Changed == nil {
			result.Changed = make(map[int]kanban.WorkspaceExchange)
		}
		result.Changed[index] = row
	}
	respondJSON(w, http.StatusOK, result)
}
