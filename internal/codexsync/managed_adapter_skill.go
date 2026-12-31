package codexsync

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

var managedPlaceholder = regexp.MustCompile(`\{\{@([A-Z][A-Z0-9_]*)\}\}`)
var managedTextExt = map[string]bool{".md": true, ".markdown": true, ".txt": true, ".sh": true, ".bash": true, ".zsh": true, ".py": true, ".js": true, ".mjs": true, ".cjs": true, ".ts": true, ".json": true, ".yml": true, ".yaml": true, ".toml": true, ".rb": true, ".ps1": true, ".cmd": true}

func managedSkills(p Paths, harness, farm string, legacy string) error {
	return managedSkillsMode(p, harness, farm, legacy, false)
}
func managedSkillsMode(p Paths, harness, farm string, legacy string, dry bool) error {
	values := map[string]string{}
	env, err := os.ReadFile(filepath.Join(p.AgentsRoot, harness, "env.yml"))
	if err != nil {
		return err
	}
	if err = yaml.Unmarshal(env, &values); err != nil {
		return err
	}
	skills := map[string]string{}
	for _, dir := range []string{filepath.Join(p.AgentsRoot, "skills"), filepath.Join(p.AgentsRoot, harness, "skills")} {
		entries, e := os.ReadDir(dir)
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return e
		}
		for _, entry := range entries {
			name := entry.Name()
			if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "__") {
				continue
			}
			src := filepath.Join(dir, name)
			info, e := os.Stat(filepath.Join(src, "SKILL.md"))
			if e == nil && info.Mode().IsRegular() {
				if harness == "codex" && dir == filepath.Join(p.AgentsRoot, harness, "skills") {
					if _, duplicate := skills[name]; duplicate {
						return fmt.Errorf("managed adapter: Codex skill %s duplicates shared skill", name)
					}
				}
				skills[name] = src
			}
		}
	}
	desired := map[string]bool{}
	rendered := map[string]bool{}
	for name, src := range skills {
		files := map[string][]byte{}
		modes := map[string]os.FileMode{}
		render := false
		err = filepath.WalkDir(src, func(path string, entry os.DirEntry, e error) error {
			if e != nil {
				return e
			}
			if path == src {
				return nil
			}
			relName, relErr := filepath.Rel(p.AgentsRoot, path)
			if relErr != nil {
				return relErr
			}
			if excludedManagedPath(filepath.ToSlash(relName)) {
				if entry.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if entry.IsDir() {
				switch entry.Name() {
				case ".git", "__pycache__", "node_modules", ".venv":
					return filepath.SkipDir
				}
				return nil
			}
			if !entry.Type().IsRegular() {
				return fmt.Errorf("managed adapter: unsupported skill entry %s", path)
			}
			b, e := os.ReadFile(path)
			if e != nil {
				return e
			}
			rel, e := filepath.Rel(src, path)
			if e != nil {
				return e
			}
			if managedTextExt[strings.ToLower(filepath.Ext(path))] && utf8.Valid(b) {
				t := string(b)
				if managedPlaceholder.MatchString(t) {
					render = true
				}
				for i := 0; i < 8 && managedPlaceholder.MatchString(t); i++ {
					var missing string
					t = managedPlaceholder.ReplaceAllStringFunc(t, func(s string) string {
						k := managedPlaceholder.FindStringSubmatch(s)[1]
						v, ok := values[k]
						if !ok {
							missing = k
							return s
						}
						return v
					})
					if missing != "" {
						return fmt.Errorf("managed adapter: unknown placeholder %s in %s", missing, path)
					}
				}
				if managedPlaceholder.MatchString(t) {
					return fmt.Errorf("managed adapter: cyclic placeholder in %s", path)
				}
				b = []byte(t)
			}
			files[rel] = b
			info, e := entry.Info()
			if e != nil {
				return e
			}
			modes[rel] = info.Mode().Perm()
			return nil
		})
		if err != nil {
			return err
		}
		target := src
		if render {
			rendered[name] = true
			target = filepath.Join(p.AgentsRoot, ".render", harness, name)
			for rel, b := range files {
				if dry {
					continue
				}
				if err = managedTrackedWriteMode(p, filepath.Join(target, rel), b, modes[rel]); err != nil {
					return err
				}
			}
			// A stale rendered file may still be discovered or executed; reject
			// until it is explicitly reconciled instead of serving old content.
			if e := checkRenderedStale(target, files); e != nil {
				return e
			}
		}
		if harness == "codex" && !render && src == filepath.Join(p.AgentsRoot, "skills", name) {
			continue
		}
		if farm != "" {
			desired[name] = true
			if dry {
				if err = preflightManagedSlot(p, filepath.Join(farm, name), target, p.AgentsRoot, legacy); err != nil {
					return err
				}
				continue
			}
			if err = managedTargetLink(p, filepath.Join(farm, name), target, p.AgentsRoot, legacy); err != nil {
				return err
			}
		}
	}
	renderRoot := filepath.Join(p.AgentsRoot, ".render", harness)
	entries, e := os.ReadDir(renderRoot)
	if e != nil && !os.IsNotExist(e) {
		return e
	}
	for _, entry := range entries {
		if entry.IsDir() && !rendered[entry.Name()] {
			if _, e := os.Stat(filepath.Join(renderRoot, entry.Name(), "SKILL.md")); e == nil {
				return fmt.Errorf("managed adapter: stale rendered skill %s", entry.Name())
			}
		}
	}
	if farm != "" && !dry {
		if err := retireStaleManagedLinks(farm, desired, p.AgentsRoot, legacy); err != nil {
			return err
		}
	}
	return nil
}

// Move recognized stale links to a hidden directory on the same filesystem.
// Their targets and all unrecognized entries are left untouched.
func retireStaleManagedLinks(farm string, desired map[string]bool, roots ...string) error {
	entries, err := os.ReadDir(farm)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var retired string
	for _, entry := range entries {
		name := entry.Name()
		if desired[name] || strings.HasPrefix(name, ".") || entry.Type()&os.ModeSymlink == 0 {
			continue
		}
		slot := filepath.Join(farm, name)
		target, e := os.Readlink(slot)
		if e != nil {
			return e
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(farm, target)
		}
		target = filepath.Clean(target)
		owned := false
		for _, root := range roots {
			rel, e := filepath.Rel(root, target)
			if e == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
				owned = true
				break
			}
		}
		if !owned || filepath.Base(target) != name {
			continue
		}
		if retired == "" {
			retired, e = os.MkdirTemp(farm, ".mindfs-retired-")
			if e != nil {
				return e
			}
		}
		if e = os.Rename(slot, filepath.Join(retired, name)); e != nil {
			return e
		}
	}
	return nil
}

func checkRenderedStale(target string, want map[string][]byte) error {
	return filepath.WalkDir(target, func(path string, d os.DirEntry, e error) error {
		if os.IsNotExist(e) {
			return nil
		}
		if e != nil {
			return e
		}
		if path == target || d.IsDir() {
			return nil
		}
		rel, e := filepath.Rel(target, path)
		if e != nil {
			return e
		}
		if _, ok := want[rel]; !ok {
			return fmt.Errorf("managed adapter: stale rendered file %s", path)
		}
		return nil
	})
}
