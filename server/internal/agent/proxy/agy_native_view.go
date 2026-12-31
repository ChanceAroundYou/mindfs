package proxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"mindfs/server/internal/agent/fold"
)

type AGYNativeCompactSetting struct {
	Available bool `json:"available"`
	Enabled   bool `json:"enabled"`
}

type AGYNativeCompactView struct {
	Status           string `json:"status"`
	Results          int    `json:"results"`
	LatestSavedBytes int    `json:"latest_saved_bytes"`
	TotalSavedBytes  int    `json:"total_saved_bytes"`
}

func (s *Server) AGYNativeCompactSetting() (AGYNativeCompactSetting, error) {
	setting := AGYNativeCompactSetting{Available: s.AGYNativeEnabled()}
	rt := s.harnessRuntimeFor(harnessAntigravity)
	if rt.archive == nil || rt.archive.Dir() == "" {
		return setting, nil
	}
	data, err := os.ReadFile(filepath.Join(rt.archive.Dir(), "native-compact.json"))
	if os.IsNotExist(err) {
		setting.Enabled = true
		return setting, nil
	}
	if err != nil {
		return setting, err
	}
	var saved struct {
		Enabled *bool `json:"enabled"`
	}
	if err = json.Unmarshal(data, &saved); err != nil || saved.Enabled == nil {
		return setting, errors.New("invalid native compact setting")
	}
	setting.Enabled = *saved.Enabled
	return setting, nil
}

func (s *Server) SetAGYNativeCompactEnabled(enabled bool) (AGYNativeCompactSetting, error) {
	rt := s.harnessRuntimeFor(harnessAntigravity)
	if !s.AGYNativeEnabled() || rt.archive == nil || rt.archive.Dir() == "" {
		return AGYNativeCompactSetting{}, errors.New("native compact unavailable")
	}
	dir := rt.archive.Dir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return AGYNativeCompactSetting{}, err
	}
	f, err := os.CreateTemp(dir, ".native-compact-*")
	if err != nil {
		return AGYNativeCompactSetting{}, err
	}
	name := f.Name()
	defer os.Remove(name)
	if err = json.NewEncoder(f).Encode(struct {
		Enabled bool `json:"enabled"`
	}{enabled}); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(name, filepath.Join(dir, "native-compact.json"))
	}
	if err != nil {
		return AGYNativeCompactSetting{}, fmt.Errorf("write native compact setting: %w", err)
	}
	return s.AGYNativeCompactSetting()
}

func (s *Server) agyNativeActive() bool {
	setting, err := s.AGYNativeCompactSetting()
	return err == nil && setting.Available && setting.Enabled
}

// AGYNativeCompactSnapshot uses the actual process and conversation ownership.
// An empty token and conversation permit historical records without asserting a live binding.
func (s *Server) AGYNativeCompactSnapshot(token, conversationID, sessionKey string) *AGYNativeCompactView {
	v := &AGYNativeCompactView{Status: "unknown"}
	if sessionKey == "" {
		return v
	}
	s.mu.Lock()
	process := s.sessions[token]
	st := s.sessions[antigravityConversationStateKey(token, conversationID)]
	bound := token != "" && validConversationID(conversationID) &&
		process != nil && process.agyNative && st != nil &&
		st.transport == process && st.sessionKey == sessionKey
	allowed := bound && st.foldAllowed
	gateway := token != "" && process != nil && !process.agyNative
	s.mu.Unlock()
	if gateway {
		return nil
	}
	setting, err := s.AGYNativeCompactSetting()
	switch {
	case err != nil || !setting.Available:
		v.Status = "guarded"
	case !setting.Enabled:
		v.Status = "off"
	case bound && !allowed:
		v.Status = "guarded"
	case bound:
		v.Status = "ready"
	}
	// A mismatched live binding must never expose another session's history.
	if token != "" && !bound {
		return v
	}
	rt := s.harnessRuntimeFor(harnessAntigravity)
	if rt.archive == nil {
		return v
	}
	for _, r := range fold.NewFirstForwardLog(rt.archive.Dir(), sessionKey).Load() {
		if !r.Native || r.OriginalBytes <= 0 || r.CompactBytes < 0 || r.CompactBytes >= r.OriginalBytes {
			continue
		}
		saved := r.OriginalBytes - r.CompactBytes
		v.Results++
		v.LatestSavedBytes = saved
		v.TotalSavedBytes += saved
	}
	return v
}
