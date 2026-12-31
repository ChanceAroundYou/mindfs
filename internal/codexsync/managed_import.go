package codexsync

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ImportManagedFiles performs an explicit, one-time style import from a
// legacy .agents tree. It leaves the source untouched and refuses conflicts.
func ImportManagedFiles(p Paths, source string) error {
	if strings.TrimSpace(source) == "" || strings.TrimSpace(p.AgentsRoot) == "" {
		return errors.New("managed import source and destination are required")
	}
	srcRoot, err := filepath.Abs(source)
	if err != nil {
		return err
	}
	dstRoot, err := filepath.Abs(p.AgentsRoot)
	if err != nil {
		return err
	}
	if srcRoot == dstRoot {
		return errors.New("managed import source and destination must differ")
	}
	if info, err := os.Lstat(srcRoot); err != nil {
		return fmt.Errorf("managed import source is unavailable: %w", err)
	} else if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("managed import source must be a real directory")
	}
	release, err := acquireLock(p.StateDir)
	if err != nil {
		return err
	}
	defer release()
	type importItem struct {
		name string
		data []byte
		mode os.FileMode
	}
	items := make([]importItem, 0)
	err = walkManaged(srcRoot, func(name, full string, info os.FileInfo) error {
		if !managedPathAllowed(name) {
			return nil
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("legacy managed path %q is not a regular file", name)
		}
		data, err := os.ReadFile(full)
		if err != nil {
			return err
		}
		if sensitiveContent(name, data) {
			return fmt.Errorf("legacy managed file %q contains credential-like content", name)
		}
		if err := validateManagedContent(name, data); err != nil {
			return fmt.Errorf("legacy managed file %q: %w", name, err)
		}
		mode := os.FileMode(0o644)
		if info.Mode().Perm()&0o100 != 0 {
			mode |= 0o100
		}
		items = append(items, importItem{name: name, data: data, mode: mode})
		return nil
	})
	if err != nil {
		return err
	}
	if len(items) == 0 {
		return errors.New("managed import source contains no allowlisted files")
	}
	// Preflight all destinations first so a conflict does not leave a partial import.
	for _, item := range items {
		full, _, err := managedFilePath(p, item.name)
		if err != nil {
			return err
		}
		if err := rejectSymlinkParents(p.AgentsRoot, item.name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		current, err := readRegularOptional(full)
		if err != nil {
			return err
		}
		if current != nil && !bytes.Equal(current, item.data) {
			return fmt.Errorf("managed import conflict at %q; source and destination were preserved", item.name)
		}
	}
	for _, item := range items {
		full, _, _ := managedFilePath(p, item.name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		current, err := readRegularOptional(full)
		if err != nil {
			return err
		}
		if current != nil {
			continue
		}
		if err := atomicWriteFile(full, item.data, item.mode); err != nil {
			return fmt.Errorf("import managed file %q: %w", item.name, err)
		}
	}
	return nil
}
