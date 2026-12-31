package codexsync

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// PrepareManagedHome preserves a fully imported legacy checkout as an adjacent
// archive before installing the compatibility entry. It refuses partial imports.
func PrepareManagedHome(p Paths) error { return WithManagedHome(p, func() error { return nil }) }

func prepareManagedHome(p Paths, onArchive func(string)) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	legacy := filepath.Join(home, ".agents")
	root, err := filepath.Abs(p.AgentsRoot)
	if err != nil {
		return err
	}
	if p.AgentsRoot == "" {
		return fmt.Errorf("managed adapter: missing agents root")
	}
	rel, err := filepath.Rel(legacy, root)
	if err != nil {
		return err
	}
	if rel == "." || (!strings.HasPrefix(rel, ".."+string(os.PathSeparator)) && rel != "..") {
		return fmt.Errorf("managed adapter: managed root must be outside legacy home")
	}
	info, err := os.Lstat(legacy)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		raw, e := os.Readlink(legacy)
		if e != nil {
			return e
		}
		if !filepath.IsAbs(raw) {
			raw = filepath.Join(home, raw)
		}
		if filepath.Clean(raw) == filepath.Clean(root) {
			return nil
		}
		return fmt.Errorf("managed adapter: external compatibility entry %s", legacy)
	}
	if !info.IsDir() {
		return fmt.Errorf("managed adapter: compatibility entry is not a directory: %s", legacy)
	}
	source := p
	source.AgentsRoot = legacy
	old, err := ManagedFiles(source)
	if err != nil {
		return fmt.Errorf("inspect legacy agents: %w", err)
	}
	current, err := ManagedFiles(p)
	if err != nil {
		return fmt.Errorf("inspect managed agents: %w", err)
	}
	if len(old) == 0 {
		return fmt.Errorf("managed adapter: legacy source has no imported files")
	}
	for name, sum := range old {
		if current[name] != sum {
			return fmt.Errorf("managed adapter: legacy file %s is not imported or has changed", name)
		}
		oldMode, e := ManagedMode(source, name)
		if e != nil {
			return e
		}
		newMode, e := ManagedMode(p, name)
		if e != nil {
			return e
		}
		if oldMode != newMode {
			return fmt.Errorf("managed adapter: legacy file %s executable mode differs", name)
		}
	}
	// Excluded or otherwise unimported files under a skill must not silently
	// disappear from discovery after the switch.
	for _, sub := range []string{"skills", "codex/skills", "claude/skills", "dsh/skills", "hermes/skills"} {
		dir := filepath.Join(legacy, filepath.FromSlash(sub))
		err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, e error) error {
			if os.IsNotExist(e) {
				return nil
			}
			if e != nil {
				return e
			}
			name, e := filepath.Rel(legacy, path)
			if e != nil {
				return e
			}
			if excludedManagedPath(filepath.ToSlash(name)) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				return nil
			}
			if _, ok := old[filepath.ToSlash(name)]; !ok {
				return fmt.Errorf("managed adapter: local skill file %s was not imported", name)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	archive, err := os.MkdirTemp(home, ".agents-archive-")
	if err != nil {
		return err
	}
	backup := filepath.Join(archive, "agents")
	if err = os.Rename(legacy, backup); err != nil {
		return err
	}
	if onArchive != nil {
		onArchive(backup)
	}
	if err = createCompatibilityLink(root, legacy); err != nil {
		if restoreErr := os.Rename(backup, legacy); restoreErr != nil {
			return fmt.Errorf("create compatibility entry: %v; restore %s: %w", err, backup, restoreErr)
		}
		if onArchive != nil {
			onArchive("")
		}
		return fmt.Errorf("create compatibility entry (legacy restored): %w", err)
	}
	return nil
}
