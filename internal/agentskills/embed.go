// Package agentskills embeds MindFS's built-in Skill suite into the binary.
//
// The skills ship as source Markdown under skills/ and are compiled into every
// platform binary (wsl/fn/pc included, none of which carry the source repo), so
// a binary upgrade is the only way to update them: there is no drift to chase
// against an external skills checkout. Daemon startup materializes the suite
// under the install directory so harnesses with a skills-discovery convention
// can also read plain files.
package agentskills

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

//go:embed skills/*.md
var skillFS embed.FS

// SkillMeta is one built-in skill's name and one-line description, parsed from
// the Markdown frontmatter.
type SkillMeta struct {
	Name        string
	Description string
}

// List returns every built-in skill, sorted by name.
func List() []SkillMeta {
	entries, err := fs.ReadDir(skillFS, "skills")
	if err != nil {
		return nil
	}
	metas := make([]SkillMeta, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		body, err := fs.ReadFile(skillFS, "skills/"+entry.Name())
		if err != nil {
			continue
		}
		metas = append(metas, parseFrontmatter(entry.Name()[:len(entry.Name())-len(".md")], string(body)))
	}
	sort.Slice(metas, func(i, j int) bool { return metas[i].Name < metas[j].Name })
	return metas
}

// Get returns the full Markdown (frontmatter included) of one skill.
func Get(name string) (string, error) {
	name = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(name), ".md"))
	if name == "" {
		return "", fmt.Errorf("agentskills: empty skill name")
	}
	body, err := fs.ReadFile(skillFS, "skills/"+name+".md")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("agentskills: skill %q not found", name)
		}
		return "", err
	}
	return string(body), nil
}

// Materialize writes the embedded suite to <dataDir>/mindfs-skills and returns
// the directory. A `.version` stamp holds the requested version: when it already
// matches, the directory is left untouched (file mtimes unchanged); when it
// differs, the directory is rebuilt from scratch so stale files from older
// binaries never linger.
func Materialize(dataDir, version string) (string, error) {
	return MaterializeTo(filepath.Join(strings.TrimSpace(dataDir), "mindfs-skills"), version)
}

// MaterializeTo is Materialize with an explicit target directory. The daemon
// uses it to land the suite exactly where the runtime preamble advertises
// MINDFS_SKILLS_DIR; tests use it to assert the version-stamp semantics on a
// path they control.
func MaterializeTo(target, version string) (string, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return "", errors.New("agentskills: empty target dir")
	}
	version = strings.TrimSpace(version)
	stampPath := filepath.Join(target, ".version")
	if current, err := os.ReadFile(stampPath); err == nil && strings.TrimSpace(string(current)) == version {
		return target, nil
	}
	// 版本变化（或首次物化）：先在临时目录完整落盘，再替换目标目录，
	// 避免写入失败时把原有物化目录删空。
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return "", err
	}
	tmp := target + ".tmp"
	_ = os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return "", err
	}
	entries, err := fs.ReadDir(skillFS, "skills")
	if err != nil {
		_ = os.RemoveAll(tmp)
		return "", err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		body, err := fs.ReadFile(skillFS, "skills/"+entry.Name())
		if err != nil {
			_ = os.RemoveAll(tmp)
			return "", err
		}
		if err := os.WriteFile(filepath.Join(tmp, entry.Name()), body, 0o644); err != nil {
			_ = os.RemoveAll(tmp)
			return "", err
		}
	}
	if err := os.WriteFile(filepath.Join(tmp, ".version"), []byte(version+"\n"), 0o644); err != nil {
		_ = os.RemoveAll(tmp)
		return "", err
	}
	if err := os.RemoveAll(target); err != nil {
		_ = os.RemoveAll(tmp)
		return "", err
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.RemoveAll(tmp)
		return "", err
	}
	return target, nil
}

// SyncToHarnessDirs copies the materialized suite into each harness's skills
// discovery directory under <target>/<skill>.md. Targets that cannot be created
// or written are skipped silently — syncing is a convenience, never a startup
// requirement. It returns the targets that were written.
func SyncToHarnessDirs(skillsDir string, targets []string) ([]string, error) {
	skillsDir = strings.TrimSpace(skillsDir)
	if skillsDir == "" {
		return nil, errors.New("agentskills: empty skills dir")
	}
	entries, err := os.ReadDir(skillsDir)
	if err != nil {
		return nil, err
	}
	written := make([]string, 0, len(targets))
	for _, target := range targets {
		target = strings.TrimSpace(target)
		if target == "" {
			continue
		}
		ok := true
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
				continue
			}
			body, err := os.ReadFile(filepath.Join(skillsDir, entry.Name()))
			if err != nil {
				ok = false
				break
			}
			if err := os.MkdirAll(target, 0o755); err != nil {
				ok = false
				break
			}
			if err := os.WriteFile(filepath.Join(target, entry.Name()), body, 0o644); err != nil {
				ok = false
				break
			}
		}
		if ok {
			written = append(written, target)
		}
	}
	return written, nil
}

// parseFrontmatter pulls `name` and `description` out of a simple
// `key: value` YAML frontmatter block. Anything unparseable degrades to the
// file's base name — the suite's own tests pin that frontmatter is present.
func parseFrontmatter(fallbackName, body string) SkillMeta {
	meta := SkillMeta{Name: fallbackName, Description: ""}
	if !strings.HasPrefix(body, "---\n") {
		return meta
	}
	rest := body[len("---\n"):]
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return meta
	}
	for _, line := range strings.Split(rest[:end], "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		switch key {
		case "name":
			if value != "" {
				meta.Name = value
			}
		case "description":
			meta.Description = value
		}
	}
	return meta
}
