package codexsync

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

func managedTrackedWrite(p Paths, path string, data []byte) error {
	return managedTrackedWriteMode(p, path, data, 0644)
}

func managedTrackedWriteMode(p Paths, path string, data []byte, mode os.FileMode) error {
	if p.StateDir == "" {
		return fmt.Errorf("managed adapter: missing state directory")
	}
	statePath := filepath.Join(p.StateDir, "managed-derived.json")
	state := map[string]string{}
	oldState, err := os.ReadFile(statePath)
	if err == nil {
		if err = json.Unmarshal(oldState, &state); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	digest := func(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("managed adapter: occupied output %s", path)
		}
		existing, e := os.ReadFile(path)
		if e != nil {
			return e
		}
		if string(existing) == string(data) {
			if state[path] == digest(data) {
				return nil
			}
			state[path] = digest(data)
			if err := os.MkdirAll(p.StateDir, 0700); err != nil {
				return err
			}
			encoded, err := json.Marshal(state)
			if err != nil {
				return err
			}
			return atomicWriteFile(statePath, encoded, 0600)
		}
		if state[path] == "" || digest(existing) != state[path] {
			return fmt.Errorf("managed adapter: modified output %s", path)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	if err = atomicWriteFile(path, data, mode); err != nil {
		return err
	}
	state[path] = digest(data)
	if err = os.MkdirAll(p.StateDir, 0700); err != nil {
		return err
	}
	b, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return atomicWriteFile(statePath, b, 0600)
}
