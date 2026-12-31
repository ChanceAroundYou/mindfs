package codexsync

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
)

func managedLink(slot, target string, roots ...string) error {
	info, err := os.Lstat(slot)
	if err == nil {
		if info.Mode()&os.ModeSymlink == 0 {
			return fmt.Errorf("managed adapter: occupied path %s", slot)
		}
		raw, e := os.Readlink(slot)
		if e != nil {
			return e
		}
		resolved := raw
		if !filepath.IsAbs(raw) {
			resolved = filepath.Join(filepath.Dir(slot), raw)
		}
		resolved = filepath.Clean(resolved)
		if resolved == filepath.Clean(target) {
			return nil
		}
		owned := false
		for _, root := range roots {
			rel, e := filepath.Rel(root, resolved)
			if e == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
				owned = true
				break
			}
		}
		// A known farm entry always points to the same skill or instruction
		// basename. A link elsewhere, even inside the old tree, is not ours.
		if !owned || filepath.Base(resolved) != filepath.Base(slot) {
			return fmt.Errorf("managed adapter: external link %s", slot)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(slot), 0755); err != nil {
		return err
	}
	rel, err := filepath.Rel(filepath.Dir(slot), target)
	if err != nil {
		return err
	}
	// Build the replacement alongside the slot before renaming it. If either
	// step fails the old link is still intact.
	tmp, err := os.CreateTemp(filepath.Dir(slot), ".mindfs-link-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if err = tmp.Close(); err != nil {
		return err
	}
	if err = os.Remove(tmpName); err != nil {
		return err
	}
	if err = os.Symlink(rel, tmpName); err != nil {
		return err
	}
	defer os.Remove(tmpName)
	return os.Rename(tmpName, slot)
}

func applyManagedLayout(p Paths) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	legacy := filepath.Join(home, ".agents")
	if _, err := os.Lstat(legacy); os.IsNotExist(err) {
		if err := createCompatibilityLink(p.AgentsRoot, legacy); err != nil {
			return fmt.Errorf("managed compatibility entry: %w", err)
		}
	} else if err != nil {
		return err
	}
	dshHome := os.Getenv("DSH_HOME")
	if dshHome == "" {
		dshHome = filepath.Join(home, ".dsh")
	}
	hermesHome := os.Getenv("HERMES_HOME")
	if hermesHome == "" {
		hermesHome = filepath.Join(home, ".hermes")
	}
	installed := func(path string) bool {
		if path == "" {
			return false
		}
		info, err := os.Stat(path)
		return err == nil && info.IsDir()
	}
	enabled := map[string]bool{"codex": installed(p.CodexHome), "claude": installed(p.ClaudeHome), "dsh": installed(dshHome), "hermes": installed(hermesHome)}
	if enabled["codex"] {
		if err := managedCodexHooks(p, legacy); err != nil {
			return err
		}
	}
	base, err := os.ReadFile(filepath.Join(p.AgentsRoot, "AGENTS.md"))
	if err != nil {
		return err
	}
	for _, spec := range []struct{ h, entry, live string }{{"codex", "AGENTS.md", p.CodexHome}, {"claude", "CLAUDE.md", p.ClaudeHome}, {"dsh", "AGENTS.md", ""}, {"hermes", "AGENTS.md", ""}} {
		if !enabled[spec.h] {
			continue
		}
		patch, err := os.ReadFile(filepath.Join(p.AgentsRoot, spec.h, spec.entry))
		if err != nil {
			return err
		}
		if strings.Count(string(patch), "{{@GLOBAL_AGENTS}}") != 1 {
			return fmt.Errorf("managed adapter: invalid %s global template", spec.h)
		}
		out := filepath.Join(p.AgentsRoot, ".render", "global", spec.h, spec.entry)
		text := strings.Replace(string(patch), "{{@GLOBAL_AGENTS}}", string(base), 1)
		text = managedRetiredInstructions(spec.h, text)
		data := []byte(text)
		if err = managedDerivedFile(p, out, data); err != nil {
			return err
		}
		if spec.live != "" {
			if err = managedTargetLink(p, filepath.Join(spec.live, spec.entry), out, p.AgentsRoot, legacy); err != nil {
				return err
			}
		}
	}
	for _, spec := range []struct{ h, farm string }{
		{"codex", filepath.Join(p.CodexHome, "skills")},
		{"claude", filepath.Join(p.ClaudeHome, "skills")},
		{"dsh", ""},
		{"hermes", filepath.Join(home, ".hermes", "agents-skills")},
	} {
		if !enabled[spec.h] {
			continue
		}
		if spec.h == "hermes" && os.Getenv("HERMES_HOME") != "" {
			spec.farm = filepath.Join(os.Getenv("HERMES_HOME"), "agents-skills")
		}
		if err := managedSkills(p, spec.h, spec.farm, legacy); err != nil {
			return err
		}
	}
	if enabled["hermes"] {
		if err := managedSoul(p, hermesHome, base); err != nil {
			return err
		}
	}
	return managedConfigPaths(p, home)
}

// managedDerivedFile never replaces an unrecognized or locally modified output.
// Its last written digest is stored outside the source tree.
func managedDerivedFile(p Paths, path string, data []byte) error {
	return managedTrackedWrite(p, path, data)
}

func managedCodexHooks(p Paths, legacy string) error {
	source := filepath.Join(p.AgentsRoot, "codex", "hooks.json")
	raw, err := os.ReadFile(source)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var value map[string]any
	if err = json.Unmarshal(raw, &value); err != nil {
		return err
	}
	replaceLegacySessionHook(value, managedHookCommand(p))
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	path := filepath.Join(p.CodexHome, "hooks.json")
	info, err := os.Lstat(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		target, e := os.Readlink(path)
		if e != nil {
			return e
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(path), target)
		}
		target = filepath.Clean(target)
		if target != filepath.Join(legacy, "codex", "hooks.json") && target != filepath.Clean(source) {
			return fmt.Errorf("managed adapter: external hook link %s", path)
		}
		old, e := os.ReadFile(path)
		if e != nil {
			return e
		}
		var oldValue map[string]any
		if e = json.Unmarshal(old, &oldValue); e != nil {
			return e
		}
		replaceLegacySessionHook(oldValue, managedHookCommand(p))
		if !reflect.DeepEqual(oldValue, value) {
			return fmt.Errorf("managed adapter: locally modified hooks %s", path)
		}
		if e = atomicWriteFile(path, data, 0600); e != nil {
			return e
		}
	}
	return managedTrackedWriteMode(p, path, data, 0600)
}

// Rewrite only the known obsolete setup instructions; canonical inputs stay intact.
func managedRetiredInstructions(harness, text string) string {
	if harness == "codex" {
		start := "日常更新链接：\n\n```bash\nbash ~/.agents/scripts/skills-sync.sh --apply\nbash ~/.agents/scripts/skills-sync.sh --check\n```\n\n首次部署钩子、全局指令和链接：\n\n```bash\nbash ~/.agents/scripts/skills-bootstrap.sh --apply\n```"
		text = strings.Replace(text, start, "共享技能和全局指令由 MindFS 管理并同步到本机。", 1)
		text = strings.Replace(text, "第三方 Skill 默认会被 Git 跟踪；需要跨设备共享时，先审阅内容，确认目录不含密钥、`.env` 或设备专属配置，再提交并在 `MANAGED_ASSETS.md` 登记。", "需要跨设备共享第三方 Skill 时，先审阅内容，确认目录不含密钥、`.env` 或设备专属配置，再通过 MindFS 管理共享文件。", 1)
	}
	if harness == "claude" {
		text = strings.Replace(text, "需要 Claude 看到新 Skill 时，运行 `~/.agents/claude/scripts/link-skills.sh --apply`。新目录默认会被 Git 跟踪；只有设备专属或运行时内容才由 `.gitignore` 排除，需要跨设备共享时确认这些内容已提交。", "共享技能由 MindFS 管理并同步到本机；需要跨设备共享时，通过 MindFS 管理共享文件。", 1)
	}
	return text
}
