package codexsync

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// WithManagedHome runs the complete local apply as one recoverable operation.
// The caller must serialize it with the existing configuration lock, and must
// restrict apply to the standard adapter and runtime paths.
func WithManagedHome(p Paths, apply func() error) error {
	if apply == nil {
		return errors.New("managed transaction: missing apply")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	if err = preflightManagedTransaction(p, home); err != nil {
		return err
	}
	private, err := managedLocalAssets(p, home)
	if err != nil {
		return err
	}
	paths, err := managedTransactionPaths(p, home)
	if err != nil {
		return err
	}
	for _, rel := range private {
		paths = append(paths, filepath.Join(p.AgentsRoot, rel))
	}
	if err = os.MkdirAll(p.StateDir, 0700); err != nil {
		return err
	}
	dir, err := os.MkdirTemp(p.StateDir, ".apply-transaction-")
	if err != nil {
		return err
	}
	snapshots := make([]managedSnapshot, 0, len(paths))
	for i, path := range paths {
		snap := managedSnapshot{path: path, backup: filepath.Join(dir, fmt.Sprintf("before-%04d", i))}
		info, e := os.Lstat(path)
		if e == nil {
			snap.present = true
			if e = copyManagedSnapshot(path, snap.backup, info); e != nil {
				return fmt.Errorf("snapshot %s: %w", path, e)
			}
		} else if !os.IsNotExist(e) {
			return e
		}
		snapshots = append(snapshots, snap)
	}
	legacy := filepath.Join(home, ".agents")
	_, beforeLegacyErr := os.Lstat(legacy)
	legacyWasMissing := os.IsNotExist(beforeLegacyErr)
	var legacyArchive string
	err = prepareManagedHome(p, func(path string) { legacyArchive = path })
	if err == nil && legacyArchive != "" {
		for _, rel := range private {
			src := filepath.Join(legacyArchive, rel)
			dst := filepath.Join(p.AgentsRoot, rel)
			data, e := os.ReadFile(src)
			if e != nil {
				err = e
				break
			}
			if e = os.MkdirAll(filepath.Dir(dst), 0700); e != nil {
				err = e
				break
			}
			if e = rejectSymlinkParents(p.AgentsRoot, filepath.ToSlash(rel)); e != nil {
				err = e
				break
			}
			f, e := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if e != nil {
				err = e
				break
			}
			_, writeErr := f.Write(data)
			closeErr := f.Close()
			if e = errors.Join(writeErr, closeErr); e != nil {
				err = e
				break
			}
		}
	}
	if err == nil {
		err = apply()
	}
	if err == nil {
		_ = os.RemoveAll(dir)
		return nil
	}
	var failures []error
	for i := len(snapshots) - 1; i >= 0; i-- {
		s := snapshots[i]
		if s.present && managedSnapshotsEqual(s.path, s.backup) {
			continue
		}
		if _, e := os.Lstat(s.path); e == nil {
			if e = os.Rename(s.path, filepath.Join(dir, fmt.Sprintf("after-%04d", i))); e != nil {
				failures = append(failures, fmt.Errorf("preserve %s: %w", s.path, e))
				continue
			}
		} else if !os.IsNotExist(e) {
			failures = append(failures, e)
			continue
		}
		if s.present {
			var e error
			if e = os.MkdirAll(filepath.Dir(s.path), 0700); e == nil {
				e = os.Rename(s.backup, s.path)
			}
			if e != nil {
				failures = append(failures, fmt.Errorf("restore %s: %w", s.path, e))
			}
		}
	}
	if legacyArchive != "" {
		if info, e := os.Lstat(legacy); e == nil {
			if info.Mode()&os.ModeSymlink == 0 {
				failures = append(failures, fmt.Errorf("compatibility entry changed during apply: %s", legacy))
			} else if e = os.Rename(legacy, filepath.Join(dir, "after-legacy")); e != nil {
				failures = append(failures, e)
			}
		} else if !os.IsNotExist(e) {
			failures = append(failures, e)
		}
		if _, e := os.Lstat(legacy); os.IsNotExist(e) {
			if e = os.Rename(legacyArchive, legacy); e != nil {
				failures = append(failures, fmt.Errorf("restore legacy home: %w", e))
			}
		}
	} else if _, e := os.Lstat(legacy); legacyWasMissing && e == nil { // A fresh compatibility entry may have been created by apply.
		// Only remove an entry that points to this transaction's source.
		if raw, e := os.Readlink(legacy); e == nil {
			if !filepath.IsAbs(raw) {
				raw = filepath.Join(home, raw)
			}
			if filepath.Clean(raw) == filepath.Clean(p.AgentsRoot) {
				if e = os.Rename(legacy, filepath.Join(dir, "after-legacy")); e != nil {
					failures = append(failures, e)
				}
			}
		}
	}
	if len(failures) > 0 {
		return fmt.Errorf("apply failed: %v; rollback incomplete (preserved at %s): %w", err, dir, errors.Join(failures...))
	}
	return fmt.Errorf("apply failed; prior files restored (changed files preserved at %s): %w", dir, err)
}

type managedSnapshot struct {
	path, backup string
	present      bool
}

func copyManagedSnapshot(src, dst string, info os.FileInfo) error {
	if info.Mode()&os.ModeSymlink != 0 {
		raw, e := os.Readlink(src)
		if e != nil {
			return e
		}
		if err := os.Symlink(raw, dst); err == nil {
			return nil
		}
		resolved := raw
		if !filepath.IsAbs(resolved) {
			resolved = filepath.Join(filepath.Dir(src), resolved)
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.IsDir() {
			return fmt.Errorf("snapshot link %s: target cannot be safely represented", src)
		}
		return createCompatibilityLink(resolved, dst)
	}
	if info.IsDir() {
		if e := os.Mkdir(dst, info.Mode().Perm()); e != nil {
			return e
		}
		entries, e := os.ReadDir(src)
		if e != nil {
			return e
		}
		for _, entry := range entries {
			child := filepath.Join(src, entry.Name())
			i, e := os.Lstat(child)
			if e != nil {
				return e
			}
			if e = copyManagedSnapshot(child, filepath.Join(dst, entry.Name()), i); e != nil {
				return e
			}
		}
		return nil
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("unsupported snapshot entry %s", src)
	}
	in, e := os.Open(src)
	if e != nil {
		return e
	}
	defer in.Close()
	out, e := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
	if e != nil {
		return e
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	return errors.Join(copyErr, closeErr)
}

func managedTransactionPaths(p Paths, home string) ([]string, error) {
	dsh := os.Getenv("DSH_HOME")
	if dsh == "" {
		dsh = filepath.Join(home, ".dsh")
	}
	hermes := os.Getenv("HERMES_HOME")
	if hermes == "" {
		hermes = filepath.Join(home, ".hermes")
	}
	paths := []string{filepath.Join(p.AgentsRoot, ".render"), filepath.Join(p.CodexHome, "skills"), filepath.Join(p.CodexHome, "AGENTS.md"), filepath.Join(p.CodexHome, "hooks.json"), p.RuntimeConfig, p.RuntimeLLMux, p.SharedDefault, p.SharedLLMux, p.SharedProviders, p.LocalSecrets, migrationMarkerPath(p.StateDir), providerMigrationMarkerPath(p.StateDir), filepath.Join(p.ClaudeHome, "skills"), filepath.Join(p.ClaudeHome, "CLAUDE.md"), p.ClaudeRuntimeSettings, p.ClaudeRuntimeMCP, p.ClaudeJSON, filepath.Join(hermes, "agents-skills"), filepath.Join(hermes, "SOUL.md"), filepath.Join(hermes, "config.yaml"), filepath.Join(hermes, "hermes-web-ui", ".ekko", "config", "config.json"), filepath.Join(p.StateDir, "managed-derived.json"), filepath.Join(p.StateDir, "managed-soul-digest"), activeProfilePath(p), profileLinkStatePath(p)}
	// Claude runtime writes through existing symlinks; snapshot those targets too.
	for _, path := range []string{p.ClaudeRuntimeSettings, p.ClaudeRuntimeMCP, p.ClaudeJSON} {
		if info, e := os.Lstat(path); e == nil && info.Mode()&os.ModeSymlink != 0 {
			target, e := filepath.EvalSymlinks(path)
			if e != nil {
				return nil, e
			}
			paths = append(paths, target)
		}
	}
	matches, err := filepath.Glob(filepath.Join(dsh, "profiles", "*", "cordis.patch.yml"))
	if err != nil {
		return nil, err
	}
	paths = append(paths, matches...)
	unique := map[string]bool{}
	out := []string{}
	for _, path := range paths {
		if path == "" {
			continue
		}
		path = filepath.Clean(path)
		if !unique[path] {
			unique[path] = true
			out = append(out, path)
		}
	}
	sort.Strings(out)
	return out, nil
}

func preflightManagedTransaction(p Paths, home string) error {
	if p.AgentsRoot == "" || p.StateDir == "" {
		return errors.New("managed transaction: missing paths")
	}

	base, err := os.ReadFile(filepath.Join(p.AgentsRoot, "AGENTS.md"))
	if err != nil {
		return err
	}
	_ = base
	for _, h := range []struct{ name, file, home string }{{"codex", "AGENTS.md", p.CodexHome}, {"claude", "CLAUDE.md", p.ClaudeHome}, {"dsh", "AGENTS.md", os.Getenv("DSH_HOME")}, {"hermes", "AGENTS.md", os.Getenv("HERMES_HOME")}} {
		path := h.home
		if path == "" {
			path = filepath.Join(home, "."+h.name)
		}
		if info, e := os.Stat(path); e != nil || !info.IsDir() {
			continue
		}
		patch, e := os.ReadFile(filepath.Join(p.AgentsRoot, h.name, h.file))
		if e != nil {
			return e
		}
		if strings.Count(string(patch), "{{@GLOBAL_AGENTS}}") != 1 {
			return fmt.Errorf("managed transaction: invalid %s template", h.name)
		}
		legacy := filepath.Join(home, ".agents")
		farm := ""
		switch h.name {
		case "codex":
			farm = filepath.Join(p.CodexHome, "skills")
		case "claude":
			farm = filepath.Join(p.ClaudeHome, "skills")
		case "hermes":
			farm = filepath.Join(path, "agents-skills")
		}
		if farm != "" {
			if info, e := os.Lstat(farm); e == nil && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
				return fmt.Errorf("managed transaction: farm is not a real directory: %s", farm)
			} else if e != nil && !os.IsNotExist(e) {
				return e
			}
		}
		if h.name == "codex" || h.name == "claude" {
			target := filepath.Join(p.AgentsRoot, ".render", "global", h.name, h.file)
			if e := preflightManagedSlot(p, filepath.Join(path, h.file), target, p.AgentsRoot, legacy); e != nil {
				return e
			}
		}
		if e := managedSkillsMode(p, h.name, farm, legacy, true); e != nil {
			return e
		}
	}
	return nil
}

// Local-only assets are copied into paths excluded from distribution. Examples
// used as test fixtures remain in the archived checkout.
func managedLocalAssets(p Paths, home string) ([]string, error) {
	legacy := filepath.Join(home, ".agents")
	var files []string
	err := filepath.WalkDir(legacy, func(path string, d fs.DirEntry, e error) error {
		if os.IsNotExist(e) {
			return nil
		}
		if e != nil {
			return e
		}
		if path == legacy || d == nil {
			return nil
		}
		rel, e := filepath.Rel(legacy, path)
		if e != nil {
			return e
		}
		for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
			switch part {
			case ".git", ".render", "node_modules", "__pycache__", "evals", "tests", "test", "fixtures":
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
		}
		if d.IsDir() {
			return nil
		}
		name := strings.ToLower(d.Name())
		if !strings.HasPrefix(name, ".env") && name != ".hostpath-allowlist" {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("managed transaction: local asset %s is not regular", rel)
		}
		dst := filepath.Join(p.AgentsRoot, rel)
		if _, e = os.Lstat(dst); e == nil {
			return fmt.Errorf("managed transaction: local asset destination already exists: %s", rel)
		} else if !os.IsNotExist(e) {
			return e
		}
		files = append(files, rel)
		return nil
	})
	return files, err
}

func preflightManagedSlot(p Paths, slot, target string, roots ...string) error {
	info, err := os.Lstat(slot)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink == 0 {
		if info.IsDir() {
			b, e := os.ReadFile(filepath.Join(slot, ".mindfs-managed-copy"))
			if e == nil && string(b) == target {
				return nil
			}
		}
		if info.Mode().IsRegular() {
			stateBytes, e := os.ReadFile(filepath.Join(p.StateDir, "managed-derived.json"))
			if e == nil {
				var state map[string]string
				if json.Unmarshal(stateBytes, &state) == nil {
					b, e := os.ReadFile(slot)
					if e == nil && state[slot] == digest(b) {
						return nil
					}
				}
			}
		}
		return fmt.Errorf("managed transaction: occupied slot %s", slot)
	}
	raw, err := os.Readlink(slot)
	if err != nil {
		return err
	}
	if !filepath.IsAbs(raw) {
		raw = filepath.Join(filepath.Dir(slot), raw)
	}
	raw = filepath.Clean(raw)
	if raw == filepath.Clean(target) {
		return nil
	}
	for _, root := range roots {
		rel, e := filepath.Rel(root, raw)
		if e == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) && filepath.Base(raw) == filepath.Base(slot) {
			return nil
		}
	}
	return fmt.Errorf("managed transaction: external link %s", slot)
}

func managedSnapshotsEqual(a, b string) bool {
	x, e := os.Lstat(a)
	if e != nil {
		return false
	}
	y, e := os.Lstat(b)
	if e != nil || x.Mode() != y.Mode() {
		return false
	}
	if x.Mode()&os.ModeSymlink != 0 {
		u, e := os.Readlink(a)
		if e != nil {
			return false
		}
		v, e := os.Readlink(b)
		return e == nil && u == v
	}
	if x.IsDir() {
		xs, e := os.ReadDir(a)
		if e != nil {
			return false
		}
		ys, e := os.ReadDir(b)
		if e != nil || len(xs) != len(ys) {
			return false
		}
		for i := range xs {
			if xs[i].Name() != ys[i].Name() || !managedSnapshotsEqual(filepath.Join(a, xs[i].Name()), filepath.Join(b, ys[i].Name())) {
				return false
			}
		}
		return true
	}
	if !x.Mode().IsRegular() || x.Size() != y.Size() {
		return false
	}
	left, e := os.ReadFile(a)
	if e != nil {
		return false
	}
	right, e := os.ReadFile(b)
	return e == nil && bytes.Equal(left, right)
}
