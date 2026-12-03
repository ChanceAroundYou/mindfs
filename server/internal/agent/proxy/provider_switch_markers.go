package proxy

import (
	"crypto/sha256"
	"encoding/hex"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"

)

// MarkProviderSwitch remembers that a Codex thread's history now spans two
// model providers. Codex carries `reasoning.encrypted_content` across the fork
// unchanged, and only the provider that produced it can decrypt it; the new
// provider rejects the whole request with `invalid_encrypted_content`. Dropping
// those items from the request is what keeps the conversation usable.
//
// The marker is written to disk because the fork's rollout keeps the old
// ciphertext forever: a process restart that forgot this decision would start
// forwarding invalid content again.
func (s *Server) MarkProviderSwitch(threadID string) {
	threadID = strings.TrimSpace(threadID)
	if s == nil || threadID == "" {
		return
	}
	s.mu.Lock()
	if s.providerSwitched == nil {
		s.providerSwitched = make(map[string]struct{})
	}
	s.providerSwitched[threadID] = struct{}{}
	dir := s.providerSwitchDir
	s.mu.Unlock()
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		log.Printf("[proxy] provider-switch.marker.mkdir dir=%s err=%v", dir, err)
		return
	}
	path := providerSwitchMarkerPath(dir, threadID)
	if err := os.WriteFile(path, []byte(threadID+"\n"), 0o600); err != nil {
		log.Printf("[proxy] provider-switch.marker.write thread=%s err=%v", ShortToken(threadID), err)
	}
}

// ProviderSwitchMarked reports whether this thread has been recorded as having
// crossed a model provider switch. It exists for callers outside the proxy
// (the pool) that need to verify the marker was written.
func (s *Server) ProviderSwitchMarked(threadID string) bool {
	return s.providerSwitchedThread(threadID)
}

// providerSwitchedThread reports whether this thread crossed a provider
// switch. The in-memory set answers the common case; a marker file makes the
// answer survive a restart.
func (s *Server) providerSwitchedThread(threadID string) bool {
	threadID = strings.TrimSpace(threadID)
	if s == nil || threadID == "" {
		return false
	}
	s.mu.Lock()
	if _, ok := s.providerSwitched[threadID]; ok {
		s.mu.Unlock()
		return true
	}
	dir := s.providerSwitchDir
	s.mu.Unlock()
	if dir == "" {
		return false
	}
	if _, err := os.Stat(providerSwitchMarkerPath(dir, threadID)); err != nil {
		return false
	}
	s.mu.Lock()
	if s.providerSwitched == nil {
		s.providerSwitched = make(map[string]struct{})
	}
	s.providerSwitched[threadID] = struct{}{}
	s.mu.Unlock()
	return true
}

func providerSwitchMarkerPath(dir, threadID string) string {
	sum := sha256.Sum256([]byte(threadID))
	return filepath.Join(dir, hex.EncodeToString(sum[:16])+".switch")
}

// providerSwitchCiphertextPath holds the snapshot of ciphertext that was in
// flight when the thread crossed providers. See stripEncryptedInput.
func providerSwitchCiphertextPath(dir, threadID string) string {
	sum := sha256.Sum256([]byte(threadID))
	return filepath.Join(dir, hex.EncodeToString(sum[:16])+".ciphertext")
}

// fingerprintCiphertext identifies one ciphertext value. Legacy rollouts replay
// the exact same bytes on every request, so the fingerprint is stable; a value
// the new provider produces is different and therefore not in the snapshot.
func fingerprintCiphertext(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// providerSwitchCiphertextIDs loads the snapshot written on the first
// post-switch request. ok=false means no snapshot yet (first pass). An existing
// but empty snapshot is meaningful: it says the first post-switch request had
// nothing to strip, so later passes must not strip blindly.
func (s *Server) providerSwitchCiphertextIDs(threadID string) (map[string]struct{}, bool) {
	threadID = strings.TrimSpace(threadID)
	if s == nil || threadID == "" {
		return nil, false
	}
	s.mu.Lock()
	dir := s.providerSwitchDir
	s.mu.Unlock()
	if dir == "" {
		return nil, false
	}
	data, err := os.ReadFile(providerSwitchCiphertextPath(dir, threadID))
	if err != nil {
		return nil, false
	}
	ids := make(map[string]struct{})
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			ids[line] = struct{}{}
		}
	}
	return ids, true
}

// recordProviderSwitchCiphertextIDs persists the snapshot, merging with the
// one already on disk so a concurrent first pass cannot erase it. Writing an
// empty set is deliberate: it initialises the snapshot so that later passes
// become value-scoped instead of stripping every ciphertext they see.
//
// Scoping exists because the marker is permanent. An unscoped strip would also
// delete ciphertext the *new* provider produced after the switch — its own
// encrypted reasoning, collaboration `agent_message` payloads and compaction
// summaries — silently shortening long conversations. Scoping by value instead
// of item id also covers compacted items, which carry no id of their own.
func (s *Server) recordProviderSwitchCiphertextIDs(threadID string, ids map[string]struct{}) {
	threadID = strings.TrimSpace(threadID)
	if s == nil || threadID == "" {
		return
	}
	s.mu.Lock()
	dir := s.providerSwitchDir
	s.mu.Unlock()
	if dir == "" {
		return
	}
	path := providerSwitchCiphertextPath(dir, threadID)
	merged := make(map[string]struct{}, len(ids))
	for id := range ids {
		merged[id] = struct{}{}
	}
	if existing, err := os.ReadFile(path); err == nil {
		for _, line := range strings.Split(string(existing), "\n") {
			line = strings.TrimSpace(line)
			if line != "" && !strings.HasPrefix(line, "#") {
				merged[line] = struct{}{}
			}
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		log.Printf("[proxy] provider-switch.ciphertext.mkdir dir=%s err=%v", dir, err)
		return
	}
	sorted := make([]string, 0, len(merged))
	for id := range merged {
		sorted = append(sorted, id)
	}
	sort.Strings(sorted)
	data := []byte("#v1\n" + strings.Join(sorted, "\n") + "\n")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		log.Printf("[proxy] provider-switch.ciphertext.write thread=%s err=%v", ShortToken(threadID), err)
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		log.Printf("[proxy] provider-switch.ciphertext.rename thread=%s err=%v", ShortToken(threadID), err)
	}
}
