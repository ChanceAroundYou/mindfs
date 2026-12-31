package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"mindfs/internal/codexsync"
)

type managedAgentReceipt struct {
	InstanceID string `json:"instance_id"`
	State      string `json:"state"`
	At         string `json:"at"`
}

func (h *HTTPHandler) agentFilesAdminGuard(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !h.localGuard(w, r, write) {
		return false
	}
	if !isDirectLoopbackRequest(r) {
		respondError(w, http.StatusForbidden, errInvalidRequest("agent file editing requires a direct loopback connection"))
		return false
	}
	if !h.NodeRole.Capabilities().AuthoritativeControlPlane {
		respondError(w, http.StatusForbidden, errInvalidRequest("agent files are controller-only"))
		return false
	}
	return true
}

func (h *HTTPHandler) handleManagedAgentFilesList(w http.ResponseWriter, r *http.Request) {
	if !h.NodeRole.Capabilities().AuthoritativeControlPlane {
		respondError(w, http.StatusForbidden, errInvalidRequest("agent files are controller-only"))
		return
	}
	paths, err := codexsync.ResolvePaths()
	if err != nil {
		respondError(w, http.StatusInternalServerError, err)
		return
	}
	manifest, err := codexsync.ManagedFiles(paths)
	if err != nil {
		respondError(w, http.StatusInternalServerError, err)
		return
	}
	files := make([]string, 0, len(manifest))
	for name := range manifest {
		if editableManagedAgentPath(name) {
			files = append(files, name)
		}
	}
	sort.Strings(files)
	receipts, err := readManagedAgentReceipts(paths.StateDir)
	if err != nil {
		respondError(w, http.StatusInternalServerError, err)
		return
	}
	canEdit := isDirectLoopbackRequest(r) && h.localHostAllowed(r.Host)
	respondJSON(w, http.StatusOK, map[string]any{"files": files, "receipts": receipts, "ready": codexsync.ManagedReady(paths), "can_edit": canEdit})
}

func (h *HTTPHandler) handleManagedAgentFileGet(w http.ResponseWriter, r *http.Request) {
	if !h.agentFilesAdminGuard(w, r, false) {
		return
	}
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if !editableManagedAgentPath(name) {
		respondError(w, http.StatusBadRequest, errInvalidRequest("unsupported managed agent file"))
		return
	}
	paths, err := codexsync.ResolvePaths()
	if err != nil {
		respondError(w, http.StatusInternalServerError, err)
		return
	}
	payload, err := codexsync.ManagedRead(paths, name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			respondError(w, http.StatusNotFound, errInvalidRequest("managed agent file not found"))
			return
		}
		respondError(w, http.StatusConflict, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"name": name, "content": string(payload), "sha256": managedAgentDigest(payload)})
}

type managedAgentFilePutRequest struct {
	Name    string `json:"name"`
	Base    string `json:"base_sha256"`
	Content string `json:"content"`
}

func (h *HTTPHandler) handleManagedAgentFilePut(w http.ResponseWriter, r *http.Request) {
	if !h.agentFilesAdminGuard(w, r, true) {
		return
	}
	if codexsync.CurrentStatus().State == "disabled" {
		respondError(w, http.StatusConflict, errInvalidRequest("managed agent sync is disabled"))
		return
	}
	paths, err := codexsync.ResolvePaths()
	if err != nil {
		respondError(w, http.StatusInternalServerError, err)
		return
	}
	if !codexsync.ManagedReady(paths) {
		respondError(w, http.StatusConflict, errInvalidRequest("managed agent files are not initialized"))
		return
	}
	rootInfo, rootErr := os.Lstat(paths.AgentsRoot)
	if rootErr != nil || !rootInfo.IsDir() || rootInfo.Mode()&os.ModeSymlink != 0 {
		respondError(w, http.StatusConflict, errInvalidRequest("managed agent directory is unavailable"))
		return
	}
	var req managedAgentFilePutRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid managed agent file request"))
		return
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		respondError(w, http.StatusBadRequest, errInvalidRequest("one JSON object required"))
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if !editableManagedAgentPath(req.Name) || len(req.Content) > 3<<20 {
		respondError(w, http.StatusBadRequest, errInvalidRequest("unsupported managed agent file or content too large"))
		return
	}
	if err := validateManagedAgentEditorContent(paths, req.Name, req.Content); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest(err.Error()))
		return
	}
	if err := codexsync.ManagedWrite(paths, req.Name, strings.TrimSpace(req.Base), []byte(req.Content)); err != nil {
		respondError(w, http.StatusConflict, err)
		return
	}
	result := codexsync.Request(r.Context())
	respondJSON(w, http.StatusAccepted, map[string]any{"name": req.Name, "sha256": managedAgentDigest([]byte(req.Content)), "sync": result})
}

var managedSkillNameLine = regexp.MustCompile(`(?m)^name:\s*([a-z0-9][a-z0-9._-]{0,95})\s*$`)

func validateManagedAgentEditorContent(paths codexsync.Paths, name, content string) error {
	if name == "codex/AGENTS.md" || name == "claude/CLAUDE.md" || name == "dsh/AGENTS.md" || name == "hermes/AGENTS.md" {
		if strings.Count(content, "{{@GLOBAL_AGENTS}}") != 1 {
			return errors.New("harness patch must contain {{@GLOBAL_AGENTS}} exactly once")
		}
	}
	parts := strings.Split(name, "/")
	var skillID string
	if len(parts) == 3 && parts[0] == "skills" && parts[2] == "SKILL.md" {
		skillID = parts[1]
	} else if len(parts) == 4 && (parts[0] == "codex" || parts[0] == "claude") && parts[1] == "skills" && parts[3] == "SKILL.md" {
		skillID = parts[2]
	}
	if skillID == "" {
		return nil
	}
	match := managedSkillNameLine.FindStringSubmatch(content)
	if len(match) != 2 || match[1] != skillID {
		return errors.New("skill frontmatter name must match its directory")
	}
	manifest, err := codexsync.ManagedFiles(paths)
	if err != nil {
		return err
	}
	var conflict string
	switch {
	case strings.HasPrefix(name, "skills/"):
		conflict = "codex/skills/" + skillID + "/SKILL.md"
	case strings.HasPrefix(name, "codex/skills/"):
		conflict = "skills/" + skillID + "/SKILL.md"
	}
	if conflict != "" {
		if _, exists := manifest[conflict]; exists {
			return errors.New("skill name conflicts between shared and Codex skill directories")
		}
	}
	return nil
}

func editableManagedAgentPath(name string) bool {
	if name == "" || path.Clean(name) != name || path.IsAbs(name) || strings.Contains(name, `\`) {
		return false
	}
	switch name {
	case "AGENTS.md", "HARNESSES.md", "codex/AGENTS.md", "claude/CLAUDE.md", "dsh/AGENTS.md", "hermes/AGENTS.md":
		return true
	}
	parts := strings.Split(name, "/")
	if len(parts) == 3 && parts[0] == "skills" && parts[2] == "SKILL.md" {
		return validAgentSkillID(parts[1])
	}
	if len(parts) == 4 && (parts[0] == "codex" || parts[0] == "claude") && parts[1] == "skills" && parts[3] == "SKILL.md" {
		return validAgentSkillID(parts[2])
	}
	if len(parts) >= 3 && parts[0] == "claude" && parts[1] == "rules" && strings.HasSuffix(name, ".md") {
		return true
	}
	return false
}

func validAgentSkillID(id string) bool {
	if id == "" || len(id) > 96 || strings.HasPrefix(id, ".") || strings.HasSuffix(id, ".") {
		return false
	}
	for _, ch := range id {
		if (ch < 'a' || ch > 'z') && (ch < '0' || ch > '9') && ch != '-' && ch != '_' && ch != '.' {
			return false
		}
	}
	return true
}

func readManagedAgentReceipts(stateDir string) ([]managedAgentReceipt, error) {
	dir := filepath.Join(stateDir, "managed-receipts")
	if info, err := os.Lstat(stateDir); errors.Is(err, os.ErrNotExist) {
		return []managedAgentReceipt{}, nil
	} else if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("managed receipt state directory is unavailable")
	}
	if info, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return []managedAgentReceipt{}, nil
	} else if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("managed receipt directory is unavailable")
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return []managedAgentReceipt{}, nil
	}
	if err != nil {
		return nil, err
	}
	receipts := make([]managedAgentReceipt, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		payload, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		var receipt managedAgentReceipt
		decoder := json.NewDecoder(bytes.NewReader(payload))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&receipt); err != nil || strings.TrimSpace(receipt.InstanceID) == "" {
			continue
		}
		receipts = append(receipts, receipt)
	}
	sort.Slice(receipts, func(i, j int) bool { return receipts[i].InstanceID < receipts[j].InstanceID })
	return receipts, nil
}

func managedAgentDigest(data []byte) string {
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}
