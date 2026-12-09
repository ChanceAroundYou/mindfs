package dispatch

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// MindFSAdapter dispatches through a running MindFS daemon: it creates a
// session with an explicit `model` field, sends the prompt, waits for the turn
// and reads the session's recorded model back. It never spawns an agent
// process directly.
type MindFSAdapter struct{}

func (a *MindFSAdapter) Name() string { return "mindfs" }

func (a *MindFSAdapter) Manifest() Manifest { return mindfsManifest }

func (a *MindFSAdapter) Preflight(ctx context.Context, env Env, model string, opts AdapterOptions) (PreflightInfo, error) {
	info := PreflightInfo{DispatchMode: "http"}
	base := mindfsBaseURL(env, opts)
	headers := mindfsHeaders(opts)
	info.Binary = base

	health, err := httpGet(ctx, env, base+"/health", headers, probeTimeout)
	info.CapabilitiesProbe = append(info.CapabilitiesProbe, "GET "+base+"/health")
	if err != nil {
		return info, wrapError(ExitPreflightFailed, "preflight_failed", "MindFS health probe failed", err)
	}
	if health.Status != 200 {
		return info, newError(ExitPreflightFailed, "preflight_failed", "MindFS health probe returned HTTP %d", health.Status)
	}
	var healthBody struct {
		OK      bool   `json:"ok"`
		Version string `json:"version"`
	}
	if err := decodeJSON(health.Body, &healthBody); err != nil || !healthBody.OK {
		return info, newError(ExitPreflightFailed, "preflight_failed", "MindFS health probe returned an unhealthy body (decode error: %v)", err)
	}
	info.Version = healthBody.Version

	entry, ok := mindfsManifestEntry(model)
	if !ok {
		return info, newError(ExitUnsupportedModel, "unsupported_model", "model %q is not in the mindfs manifest", model)
	}
	info.Agent = entry.Agent

	agents, err := httpGet(ctx, env, base+"/api/agents", headers, catalogTimeout)
	info.CatalogProbe = "GET " + base + "/api/agents"
	if err != nil {
		return info, wrapError(ExitPreflightFailed, "preflight_failed", "MindFS agent catalog probe failed", err)
	}
	if agents.Status != 200 {
		return info, newError(ExitPreflightFailed, "preflight_failed", "MindFS agent catalog probe returned HTTP %d", agents.Status)
	}
	catalog, err := parseMindFSAgents(agents.Body)
	if err != nil {
		return info, wrapError(ExitPreflightFailed, "preflight_failed", "MindFS agent catalog returned invalid JSON", err)
	}
	agent, ok := catalog[entry.Agent]
	if !ok {
		return info, newError(ExitPreflightFailed, "unsupported_on_node", "MindFS agent %q is not registered on this node", entry.Agent)
	}
	if !agent.Installed || !agent.Available {
		return info, newError(ExitPreflightFailed, "unsupported_on_node", "MindFS agent %q is installed=%v available=%v on this node", entry.Agent, agent.Installed, agent.Available)
	}
	baseModel, _ := splitLongContext(model)
	if !agent.hasModel(baseModel) {
		return info, newError(ExitUnsupportedModel, "unsupported_model", "model %q is not in the live catalog of MindFS agent %q", model, entry.Agent)
	}
	info.CredentialsSource = "mindfs.agent." + entry.Agent + ".available"

	rootID, err := resolveMindFSRoot(ctx, env, base, headers, opts)
	if err != nil {
		return info, wrapError(ExitPreflightFailed, "preflight_failed", "MindFS project root resolution failed (pass --root)", err)
	}
	info.RootID = rootID
	return info, nil
}

func (a *MindFSAdapter) Dispatch(ctx context.Context, env Env, req DispatchRequest) (DispatchResult, error) {
	result := DispatchResult{Agent: req.Agent}
	base := mindfsBaseURL(env, req.Options)
	headers := mindfsHeaders(req.Options)
	if req.RootID == "" || req.Agent == "" {
		return result, newError(ExitPreflightFailed, "preflight_failed", "mindfs dispatch is missing the preflight root/agent")
	}

	name := "dispatch-" + env.Now().UTC().Format("20060102T150405Z")
	createURL := base + "/api/sessions"
	result.Invocation = fmt.Sprintf(`POST %s {"root_id":%q,"agent":%q,"model":%q,"name":%q}`, createURL, req.RootID, req.Agent, req.Model, name)
	created, err := httpPost(ctx, env, createURL, map[string]any{
		"root_id": req.RootID,
		"agent":   req.Agent,
		"model":   req.Model,
		"name":    name,
	}, headers, probeTimeout)
	if err != nil {
		return result, wrapError(ExitDispatchFailed, "dispatch_failed", "MindFS session creation failed", err)
	}
	if created.Status != 200 && created.Status != 201 {
		return result, newError(ExitDispatchFailed, "dispatch_failed", "MindFS session creation returned %s", httpStatus(created))
	}
	var createBody struct {
		SessionKey string `json:"session_key"`
		Agent      string `json:"agent"`
		Model      string `json:"model"`
	}
	if err := decodeJSON(created.Body, &createBody); err != nil || strings.TrimSpace(createBody.SessionKey) == "" {
		return result, wrapError(ExitDispatchFailed, "dispatch_failed", "MindFS session creation returned no session_key", err)
	}
	key := createBody.SessionKey
	result.ChildSessionID = key
	if createBody.Agent != "" {
		result.Agent = createBody.Agent
	}

	msgURL := base + "/api/sessions/" + url.PathEscape(key) + "/messages"
	result.Invocation += "; POST " + msgURL
	sent, err := httpPost(ctx, env, msgURL, map[string]any{
		"root_id": req.RootID,
		"message": req.Prompt,
	}, headers, probeTimeout)
	if err != nil {
		return result, wrapError(ExitDispatchFailed, "dispatch_failed", "MindFS message send failed", err)
	}
	if sent.Status != 200 && sent.Status != 202 {
		return result, newError(ExitDispatchFailed, "dispatch_failed", "MindFS message send returned %s", httpStatus(sent))
	}
	var sendBody struct {
		RequestID string `json:"request_id"`
	}
	if err := decodeJSON(sent.Body, &sendBody); err != nil || strings.TrimSpace(sendBody.RequestID) == "" {
		return result, wrapError(ExitDispatchFailed, "dispatch_failed", "MindFS message send returned no request_id", err)
	}

	reply, err := waitMindFSTurn(ctx, env, base, headers, req.RootID, key, sendBody.RequestID)
	if err != nil {
		return result, err
	}
	result.ReplyText = reply

	detailURL := base + "/api/sessions/" + url.PathEscape(key) + "?root=" + url.QueryEscape(req.RootID)
	detail, err := httpGet(ctx, env, detailURL, headers, probeTimeout)
	if err != nil {
		return result, wrapError(ExitDispatchFailed, "dispatch_failed", "MindFS session read-back failed", err)
	}
	if detail.Status != 200 {
		return result, newError(ExitDispatchFailed, "dispatch_failed", "MindFS session read-back returned %s", httpStatus(detail))
	}
	var detailBody struct {
		Model string `json:"model"`
	}
	if err := decodeJSON(detail.Body, &detailBody); err != nil {
		return result, wrapError(ExitDispatchFailed, "dispatch_failed", "MindFS session read-back returned invalid JSON", err)
	}
	result.ChildReportedModel = strings.TrimSpace(detailBody.Model)
	result.ChildReportedModelSource = "mindfs.session.model"
	if result.ChildReportedModel == "" {
		result.ChildReportedModel = strings.TrimSpace(createBody.Model)
		result.ChildReportedModelSource = "mindfs.create_session.model"
	}
	if result.ChildReportedModel == "" {
		return result, newError(ExitPreflightFailed, "model_unverified", "MindFS session %s did not record a model; refusing to report success", key)
	}
	return result, nil
}

type mindfsAgent struct {
	Name      string
	Installed bool
	Available bool
	Models    map[string]struct{}
}

func (a mindfsAgent) hasModel(model string) bool {
	_, ok := a.Models[model]
	return ok
}

func parseMindFSAgents(body []byte) (map[string]mindfsAgent, error) {
	var payload struct {
		Agents []struct {
			Name      string `json:"name"`
			Installed bool   `json:"installed"`
			Available bool   `json:"available"`
			Models    []struct {
				ID string `json:"id"`
			} `json:"models"`
		} `json:"agents"`
	}
	if err := decodeJSON(body, &payload); err != nil {
		return nil, err
	}
	out := make(map[string]mindfsAgent, len(payload.Agents))
	for _, a := range payload.Agents {
		models := make(map[string]struct{}, len(a.Models))
		for _, m := range a.Models {
			if id := strings.TrimSpace(m.ID); id != "" {
				models[id] = struct{}{}
			}
		}
		out[a.Name] = mindfsAgent{Name: a.Name, Installed: a.Installed, Available: a.Available, Models: models}
	}
	return out, nil
}

func mindfsManifestEntry(model string) (ManifestEntry, bool) {
	base, _ := splitLongContext(strings.TrimSpace(model))
	entry, ok := mindfsManifest.Entries[canonicalAlias(base)]
	return entry, ok
}

type mindfsDir struct {
	ID       string `json:"id"`
	RootPath string `json:"root_path"`
}

func resolveMindFSRoot(ctx context.Context, env Env, base string, headers map[string]string, opts AdapterOptions) (string, error) {
	res, err := httpGet(ctx, env, base+"/api/dirs", headers, probeTimeout)
	if err != nil {
		return "", err
	}
	if res.Status != 200 {
		return "", fmt.Errorf("/api/dirs returned %s", httpStatus(res))
	}
	var dirs []mindfsDir
	if err := decodeJSON(res.Body, &dirs); err != nil {
		return "", err
	}
	want := strings.TrimSpace(opts.MindFSRoot)
	if want != "" {
		for _, dir := range dirs {
			if dir.ID == want || samePath(dir.RootPath, want) {
				return dir.ID, nil
			}
		}
		return "", fmt.Errorf("root %q is not registered; known ids: %s", want, mindfsRootIDs(dirs))
	}
	workDir := strings.TrimSpace(opts.WorkDir)
	if workDir == "" {
		workDir, _ = os.Getwd()
	}
	workDir, _ = filepath.Abs(workDir)
	for _, dir := range dirs {
		if samePath(dir.RootPath, workDir) {
			return dir.ID, nil
		}
	}
	return "", fmt.Errorf("working directory %q is not a registered MindFS root; pass --root (known ids: %s)", workDir, mindfsRootIDs(dirs))
}

func mindfsRootIDs(dirs []mindfsDir) string {
	ids := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		if dir.ID != "" {
			ids = append(ids, dir.ID)
		}
	}
	if len(ids) == 0 {
		return "none"
	}
	return strings.Join(ids, ", ")
}

func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	cleanA, errA := filepath.Abs(filepath.Clean(a))
	cleanB, errB := filepath.Abs(filepath.Clean(b))
	if errA != nil || errB != nil {
		return false
	}
	if cleanA == cleanB {
		return true
	}
	realA, errA := filepath.EvalSymlinks(cleanA)
	realB, errB := filepath.EvalSymlinks(cleanB)
	return errA == nil && errB == nil && realA == realB
}

func waitMindFSTurn(ctx context.Context, env Env, base string, headers map[string]string, rootID, key, requestID string) (string, error) {
	waitURL := base + "/api/sessions/" + url.PathEscape(key) + "/turns/" + url.PathEscape(requestID) + "/wait?root=" + url.QueryEscape(rootID) + "&timeout=20s"
	for {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", newError(ExitDispatchFailed, "dispatch_timeout", "MindFS turn %s exceeded the dispatch timeout", requestID)
		}
		res, err := httpGet(ctx, env, waitURL, headers, 30*time.Second)
		if err != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return "", newError(ExitDispatchFailed, "dispatch_timeout", "MindFS turn %s exceeded the dispatch timeout", requestID)
			}
			return "", wrapError(ExitDispatchFailed, "dispatch_failed", "MindFS turn wait failed", err)
		}
		if res.Status != 200 {
			return "", newError(ExitDispatchFailed, "dispatch_failed", "MindFS turn wait returned %s", httpStatus(res))
		}
		var outcome struct {
			Status    string `json:"status"`
			ReplyText string `json:"reply_text"`
			Error     string `json:"error"`
		}
		if err := decodeJSON(res.Body, &outcome); err != nil {
			return "", wrapError(ExitDispatchFailed, "dispatch_failed", "MindFS turn wait returned invalid JSON", err)
		}
		switch outcome.Status {
		case "completed":
			return outcome.ReplyText, nil
		case "queued", "running":
			continue
		case "failed", "cancelled", "awaiting_user":
			if outcome.Error != "" {
				return "", newError(ExitDispatchFailed, "dispatch_failed", "MindFS turn %s ended as %s: %s", requestID, outcome.Status, outcome.Error)
			}
			return "", newError(ExitDispatchFailed, "dispatch_failed", "MindFS turn %s ended as %s", requestID, outcome.Status)
		default:
			return "", newError(ExitDispatchFailed, "dispatch_failed", "MindFS turn %s returned unknown status %q", requestID, outcome.Status)
		}
	}
}

func mindfsBaseURL(env Env, opts AdapterOptions) string {
	if v := strings.TrimSpace(opts.MindFSBaseURL); v != "" {
		return strings.TrimRight(v, "/")
	}
	if v := strings.TrimSpace(env.Getenv("MINDFS_DISPATCH_BASE_URL")); v != "" {
		return strings.TrimRight(v, "/")
	}
	return "http://127.0.0.1:7331/mindfs"
}

func mindfsHeaders(opts AdapterOptions) map[string]string {
	headers := map[string]string{}
	if opts.MindFSToken != "" {
		headers["X-MindFS-Local-CLI-Token"] = opts.MindFSToken
	}
	if opts.CallerToken != "" {
		headers["X-MindFS-Caller-Token"] = opts.CallerToken
	}
	return headers
}

func httpStatus(res httpResult) string {
	snippet := truncateForError(res.Body)
	if snippet == "" {
		return fmt.Sprintf("HTTP %d", res.Status)
	}
	return fmt.Sprintf("HTTP %d: %s", res.Status, snippet)
}
