package codexsync

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ManagedFiles returns hashes for files that belong to the shared agent tree.
// Paths in the result always use slash separators and hashes are lowercase SHA-256.
func ManagedFiles(p Paths) (map[string]string, error) {
	result := make(map[string]string)
	if strings.TrimSpace(p.AgentsRoot) == "" {
		return nil, errors.New("managed agents root is empty")
	}
	err := walkManaged(p.AgentsRoot, func(name string, full string, info os.FileInfo) error {
		if !managedPathAllowed(name) {
			return nil
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("managed path %q is not a regular file", name)
		}
		b, err := os.ReadFile(full)
		if err != nil {
			return fmt.Errorf("read managed file %q: %w", name, err)
		}
		if sensitiveContent(name, b) {
			return fmt.Errorf("managed file %q contains credential-like content", name)
		}
		if err := validateManagedContent(name, b); err != nil {
			return err
		}
		result[name] = digest(b)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// ManagedRead reads one allowlisted managed file without following symlinks.
func ManagedRead(p Paths, name string) ([]byte, error) {
	full, clean, err := managedFilePath(p, name)
	if err != nil {
		return nil, err
	}
	if !managedPathAllowed(clean) {
		return nil, fmt.Errorf("managed path %q is outside the shared-file allowlist", clean)
	}
	if err := rejectSymlinkParents(p.AgentsRoot, clean); err != nil {
		return nil, err
	}
	info, err := os.Lstat(full)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("managed path %q is not a regular file", clean)
	}
	b, err := os.ReadFile(full)
	if err != nil {
		return nil, err
	}
	if sensitiveContent(clean, b) {
		return nil, fmt.Errorf("managed file %q contains credential-like content", clean)
	}
	if err := validateManagedContent(clean, b); err != nil {
		return nil, err
	}
	return b, nil
}

// ManagedWrite applies a compare-and-swap write. An empty base digest means
// create-only; a non-empty digest must match the current contents.
func ManagedWrite(p Paths, name, base string, data []byte) error {
	full, clean, err := managedFilePath(p, name)
	if err != nil {
		return err
	}
	if !managedPathAllowed(clean) {
		return fmt.Errorf("managed path %q is outside the shared-file allowlist", clean)
	}
	if sensitiveContent(clean, data) {
		return fmt.Errorf("managed file %q contains credential-like content", clean)
	}
	if err := validateManagedContent(clean, data); err != nil {
		return err
	}
	release, err := acquireLock(p.StateDir)
	if err != nil {
		return err
	}
	defer release()
	if err := rejectSymlinkParents(p.AgentsRoot, clean); err != nil {
		return err
	}
	current, readErr := readRegularOptional(full)
	if readErr != nil {
		return readErr
	}
	if base == "" {
		if current != nil {
			return fmt.Errorf("managed file %q already exists", clean)
		}
	} else {
		if current == nil || digest(current) != strings.ToLower(base) {
			return fmt.Errorf("managed file %q changed since it was read", clean)
		}
	}
	if current != nil {
		if err := backupManaged(p.StateDir, clean, current); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	mode := os.FileMode(0o644)
	if current != nil {
		if info, err := os.Lstat(full); err == nil && info.Mode().Perm()&0o100 != 0 {
			mode |= 0o100
		}
	}
	return atomicWriteFile(full, data, mode)
}

// ManagedRetire moves a managed file into the local backup area if its digest
// still matches base. The file is never permanently deleted.
func ManagedRetire(p Paths, name, base string) error {
	full, clean, err := managedFilePath(p, name)
	if err != nil {
		return err
	}
	if !managedPathAllowed(clean) {
		return fmt.Errorf("managed path %q is outside the shared-file allowlist", clean)
	}
	release, err := acquireLock(p.StateDir)
	if err != nil {
		return err
	}
	defer release()
	if err := rejectSymlinkParents(p.AgentsRoot, clean); err != nil {
		return err
	}
	current, err := readRegularOptional(full)
	if err != nil {
		return err
	}
	if current == nil || base == "" || digest(current) != strings.ToLower(base) {
		return fmt.Errorf("managed file %q changed since it was read", clean)
	}
	dst, err := backupPath(p.StateDir, clean)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	if err := os.Rename(full, dst); err != nil {
		return err
	}
	return nil
}

// ManagedMode reports whether the owner execute bit is set.
func ManagedMode(p Paths, name string) (bool, error) {
	full, clean, err := managedFilePath(p, name)
	if err != nil {
		return false, err
	}
	if !managedPathAllowed(clean) {
		return false, fmt.Errorf("managed path %q is outside the shared-file allowlist", clean)
	}
	if err := rejectSymlinkParents(p.AgentsRoot, clean); err != nil {
		return false, err
	}
	info, err := os.Lstat(full)
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("managed path %q is not a regular file", clean)
	}
	return info.Mode().Perm()&0o100 != 0, nil
}

// ManagedSetMode changes only the owner execute bit and requires a current
// content digest, so a stale mode update cannot modify a newer file.
func ManagedSetMode(p Paths, name, baseDigest string, executable bool) error {
	full, clean, err := managedFilePath(p, name)
	if err != nil {
		return err
	}
	if !managedPathAllowed(clean) {
		return fmt.Errorf("managed path %q is outside the shared-file allowlist", clean)
	}
	release, err := acquireLock(p.StateDir)
	if err != nil {
		return err
	}
	defer release()
	if err := rejectSymlinkParents(p.AgentsRoot, clean); err != nil {
		return err
	}
	b, err := readRegularOptional(full)
	if err != nil {
		return err
	}
	if b == nil || baseDigest == "" || digest(b) != strings.ToLower(baseDigest) {
		return fmt.Errorf("managed file %q changed since it was read", clean)
	}
	info, err := os.Lstat(full)
	if err != nil {
		return err
	}
	mode := info.Mode().Perm() & 0o666
	if executable {
		mode |= 0o100
	}
	return os.Chmod(full, mode)
}

// ManagedReady distinguishes a successfully initialized empty tree from a
// node that has not imported or fetched the managed tree yet.
func ManagedReady(p Paths) bool {
	info, err := os.Lstat(managedReadyPath(p.StateDir))
	return err == nil && info.Mode().IsRegular()
}

func MarkManagedReady(p Paths) error {
	if strings.TrimSpace(p.StateDir) == "" {
		return errors.New("managed state directory is empty")
	}
	return atomicWriteFile(managedReadyPath(p.StateDir), []byte("{\"version\":1}\n"), 0o600)
}

func managedReadyPath(stateDir string) string {
	return filepath.Join(stateDir, "managed-files-ready.json")
}
