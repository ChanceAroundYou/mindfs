// Package profile 管理 MindFS 的命名启动身份（controller / worker / edge）。
//
// 同一份安装可以在 <config-dir>/profiles/<name>/config.json 下保存多份启动配置，
// 用 <config-dir>/active-profile 里的名字选当前生效的那份。切换只改指针，由服务
// 下次重启时生效 —— 本包不启动、不重启任何服务。
//
// 目录布局（Root 就是 <config-dir>，通常是 os.UserConfigDir()/mindfs）：
//
//	<root>/active-profile                     当前 profile 名（纯文本）
//	<root>/profiles/<name>/config.json        该 profile 的启动配置
//	<root>/profiles/.state.json               全局健康状态（good/pending/previous）
//	<root>/config.json                        改造前的单份配置，迁移后成为 profile "default"
//
// 解析只在进程启动时做一次；调用方应把 Selection.ConfigPath 传给所有写配置的路径，
// 不要在写配置时重新跟随 active 指针（避免激活与写入之间的 TOCTOU）。
package profile

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	// ActiveFileName 是当前 profile 指针文件名。
	ActiveFileName = "active-profile"
	// ProfilesDirName 是 profile 目录名。
	ProfilesDirName = "profiles"
	// ConfigFileName 是每个 profile 的启动配置文件名。
	ConfigFileName = "config.json"
	// StateFileName 是 profiles 下的全局状态文件名。
	StateFileName = ".state.json"
	// DefaultName 是旧单份配置迁移后的 profile 名。
	DefaultName = "default"
	// DefaultPendingGrace 是启动 pending 判定默认宽限期。
	DefaultPendingGrace = 90 * time.Second
)

// Selection.Source 的取值。
const (
	SourceExplicit = "explicit"
	SourceActive   = "active"
	SourceLegacy   = "legacy"
	SourceDefault  = "default"
)

// profileNamePattern：小写字母/数字开头，之后只允许小写字母、数字、连字符，最多 32 字节。
// 同时拒绝 "." / ".." 与路径分隔符。
var profileNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// ValidateName 校验 profile 名。
func ValidateName(name string) error {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return errors.New("profile 名称不能为空")
	}
	if trimmed == "." || trimmed == ".." {
		return fmt.Errorf("profile 名称 %q 非法", trimmed)
	}
	if !profileNamePattern.MatchString(trimmed) {
		return fmt.Errorf("profile 名称 %q 非法：只允许小写字母、数字、连字符，且以字母或数字开头（最长 32 字节）", trimmed)
	}
	return nil
}

// Selection 描述「本进程该读哪份配置」以及配套的运行时目录。
//
// StateDir / TokenDir 通常与 ProfileDir 相同，但迁移来的 legacy default 必须沿用
// 改造前的共享位置（Root），否则现有 edge 会找不到 token、controller 会换 token。
// StateDir 供 control_sync.db / UI mirror 使用，TokenDir 供 control_sync.token 使用。
type Selection struct {
	Name       string
	ConfigPath string
	Dir        string
	StateDir   string
	TokenDir   string
	Source     string // explicit|active|legacy|default
	Explicit   bool
}

// BootSelection 是 ResolveForBoot 的结果；RolledBackFrom 非空表示发生了回退。
type BootSelection struct {
	Selection
	RolledBackFrom string
}

// State 是 <root>/profiles/.state.json 的全局健康状态。
type State struct {
	LastGoodProfile     string `json:"last_good_profile,omitempty"`
	LastGoodAt          string `json:"last_good_at,omitempty"`
	PreviousGoodProfile string `json:"previous_good_profile,omitempty"`
	PendingProfile      string `json:"pending_profile,omitempty"`
	PendingAt           string `json:"pending_at,omitempty"`
	LastError           string `json:"last_error,omitempty"`
	// LegacyDefault 标记 default 是从旧 <root>/config.json 迁移来的：这种
	// default 的 token/control_sync.db 一直在 Root，即使旧文件后来被删掉也不能
	// 悄悄换到 profiles/default/（那会让 edge 掉同步、controller 换 token）。
	LegacyDefault bool `json:"legacy_default,omitempty"`
}

// Profile 是 List / Status 展示的一项。
type Profile struct {
	Name       string   `json:"name"`
	ConfigPath string   `json:"config_path"`
	Dir        string   `json:"dir"`
	Active     bool     `json:"active"`
	Role       string   `json:"role,omitempty"`
	Valid      bool     `json:"valid"`
	Legacy     bool     `json:"legacy"`
	LastGood   bool     `json:"last_good"`
	Pending    bool     `json:"pending"`
	Warnings   []string `json:"warnings,omitempty"`
}

// Status 是 Status(name) 的完整视图。
type Status struct {
	Profile    Profile
	State      State
	ActiveName string
}

// Store 绑定一个 <config-dir>。
type Store struct {
	Root string
}

// NewStore 返回绑定到 configDir（即 MindFSConfigDir()）的 Store。
func NewStore(configDir string) *Store {
	return &Store{Root: strings.TrimSpace(configDir)}
}

// ProfilesDir 返回 <root>/profiles。
func (s *Store) ProfilesDir() string {
	return filepath.Join(s.Root, ProfilesDirName)
}

// ProfileDir 返回 <root>/profiles/<name>。
func (s *Store) ProfileDir(name string) string {
	return filepath.Join(s.ProfilesDir(), strings.TrimSpace(name))
}

// ConfigPath 返回 <root>/profiles/<name>/config.json。
func (s *Store) ConfigPath(name string) string {
	return filepath.Join(s.ProfileDir(name), ConfigFileName)
}

// ActivePath 返回 <root>/active-profile。
func (s *Store) ActivePath() string {
	return filepath.Join(s.Root, ActiveFileName)
}

// StatePath 返回 <root>/profiles/.state.json。
func (s *Store) StatePath() string {
	return filepath.Join(s.ProfilesDir(), StateFileName)
}

// Resolve 决定本进程该读哪份配置。
//
// 顺序：显式路径 > active-profile > 旧 <root>/config.json（迁移为 default）> 默认路径。
// 显式路径永远优先，且不会写 active-profile。
func (s *Store) Resolve(explicitPath string) (Selection, error) {
	if path := strings.TrimSpace(explicitPath); path != "" {
		dir := filepath.Dir(path)
		return Selection{
			ConfigPath: path,
			Dir:        dir,
			StateDir:   dir,
			TokenDir:   dir,
			Source:     SourceExplicit,
			Explicit:   true,
		}, nil
	}
	name, active, err := s.activeName()
	if err != nil {
		return Selection{}, err
	}
	if active {
		if err := ValidateName(name); err != nil {
			return Selection{}, fmt.Errorf("active profile 非法: %w", err)
		}
		path := s.ConfigPath(name)
		if _, statErr := os.Stat(path); statErr != nil {
			return Selection{}, fmt.Errorf("active profile %q 的配置不可用: %w", name, statErr)
		}
		stateDir, tokenDir := s.runtimeDirs(name)
		return Selection{Name: name, ConfigPath: path, Dir: s.ProfileDir(name), StateDir: stateDir, TokenDir: tokenDir, Source: SourceActive}, nil
	}
	legacy := filepath.Join(s.Root, ConfigFileName)
	if _, statErr := os.Stat(legacy); statErr == nil {
		if err := s.EnsureMigrated(); err != nil {
			return Selection{}, err
		}
		stateDir, tokenDir := s.runtimeDirs(DefaultName)
		return Selection{Name: DefaultName, ConfigPath: s.ConfigPath(DefaultName), Dir: s.ProfileDir(DefaultName), StateDir: stateDir, TokenDir: tokenDir, Source: SourceLegacy}, nil
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return Selection{}, fmt.Errorf("profile: stat %s: %w", legacy, statErr)
	}
	// 都没有：默认指向 profiles/default/config.json，文件可以不存在。
	stateDir, tokenDir := s.runtimeDirs(DefaultName)
	return Selection{Name: DefaultName, ConfigPath: s.ConfigPath(DefaultName), Dir: s.ProfileDir(DefaultName), StateDir: stateDir, TokenDir: tokenDir, Source: SourceDefault}, nil
}

// ResolveForRead 与 Resolve 同序，但不写任何文件：有旧 <root>/config.json 且无
// active 指针时直接读旧文件，不执行 EnsureMigrated、不动 active-profile 和状态。
// 供只读/管理命令使用 —— 它们不该因为查一次状态就改变启动身份。
func (s *Store) ResolveForRead(explicitPath string) (Selection, error) {
	if path := strings.TrimSpace(explicitPath); path != "" {
		return Selection{ConfigPath: path, Dir: filepath.Dir(path), StateDir: filepath.Dir(path), TokenDir: filepath.Dir(path), Source: SourceExplicit, Explicit: true}, nil
	}
	name, active, err := s.activeName()
	if err != nil {
		return Selection{}, err
	}
	if active {
		if err := ValidateName(name); err != nil {
			return Selection{}, fmt.Errorf("active profile 非法: %w", err)
		}
		path := s.ConfigPath(name)
		if _, statErr := os.Stat(path); statErr != nil {
			return Selection{}, fmt.Errorf("active profile %q 的配置不可用: %w", name, statErr)
		}
		stateDir, tokenDir := s.runtimeDirs(name)
		return Selection{Name: name, ConfigPath: path, Dir: s.ProfileDir(name), StateDir: stateDir, TokenDir: tokenDir, Source: SourceActive}, nil
	}
	legacy := filepath.Join(s.Root, ConfigFileName)
	if _, statErr := os.Stat(legacy); statErr == nil {
		stateDir, tokenDir := s.runtimeDirs(DefaultName)
		return Selection{Name: DefaultName, ConfigPath: legacy, Dir: s.Root, StateDir: stateDir, TokenDir: tokenDir, Source: SourceLegacy}, nil
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return Selection{}, fmt.Errorf("profile: stat %s: %w", legacy, statErr)
	}
	stateDir, tokenDir := s.runtimeDirs(DefaultName)
	return Selection{Name: DefaultName, ConfigPath: s.ConfigPath(DefaultName), Dir: s.ProfileDir(DefaultName), StateDir: stateDir, TokenDir: tokenDir, Source: SourceDefault}, nil
}

// ResolveForBoot 在 Resolve 之上做「非法 active profile 自动回退 last good」。
//
// 只对 active-profile 指针选中的 profile 做校验：激活到非法 profile 时绝不静默运行，
// 先尝试 Rollback()，成功则返回回退后的 Selection，并把坏 profile 名放在
// RolledBackFrom 里供调用方告警。显式 -config 与尚未迁移的 legacy/default 保持
// 改造前的宽松行为（role 归一化仍由服务端做）。
func (s *Store) ResolveForBoot(explicitPath string) (BootSelection, error) {
	sel, err := s.Resolve(explicitPath)
	if err != nil {
		if strings.TrimSpace(explicitPath) != "" {
			return BootSelection{}, err
		}
		// active 指针本身坏了（名称非法 / 配置缺失）时 Resolve 直接报错；这里仍要
		// 尝试回退 previous good，而不是把整台机器卡死在坏指针上。
		failed := s.activeNameBestEffort()
		if target, rbErr := s.Rollback(); rbErr == nil && target != "" {
			if rb, selErr := s.Select(target); selErr == nil {
				return BootSelection{Selection: rb, RolledBackFrom: failed}, nil
			}
		}
		return BootSelection{}, err
	}
	if sel.Explicit || sel.Source != SourceActive {
		return BootSelection{Selection: sel}, nil
	}
	if _, statErr := os.Stat(sel.ConfigPath); errors.Is(statErr, os.ErrNotExist) {
		return BootSelection{Selection: sel}, nil
	} else if statErr != nil {
		return BootSelection{}, fmt.Errorf("profile: stat %s: %w", sel.ConfigPath, statErr)
	}
	if err := s.Validate(sel.Name); err == nil {
		return BootSelection{Selection: sel}, nil
	} else if target, rbErr := s.Rollback(); rbErr != nil {
		return BootSelection{}, fmt.Errorf("profile %q 无效 (%v)，回退失败: %w", sel.Name, err, rbErr)
	} else if target == "" {
		return BootSelection{}, fmt.Errorf("profile %q 无效且没有可回退的 last known good: %w", sel.Name, err)
	} else {
		rb, selErr := s.Select(target)
		if selErr != nil {
			return BootSelection{}, selErr
		}
		return BootSelection{Selection: rb, RolledBackFrom: sel.Name}, nil
	}
}

// activeNameBestEffort 读取 active-profile 原文（不校验），用于回退告警。
func (s *Store) activeNameBestEffort() string {
	payload, err := os.ReadFile(s.ActivePath())
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(payload))
}

// Select 返回指定命名 profile 的 Selection（不跟随 active 指针）。
func (s *Store) Select(name string) (Selection, error) {
	if err := ValidateName(name); err != nil {
		return Selection{}, err
	}
	path := s.ConfigPath(name)
	if _, err := os.Stat(path); err != nil {
		return Selection{}, fmt.Errorf("profile %q 的配置不可用: %w", name, err)
	}
	stateDir, tokenDir := s.runtimeDirs(name)
	return Selection{Name: name, ConfigPath: path, Dir: s.ProfileDir(name), StateDir: stateDir, TokenDir: tokenDir, Source: SourceActive}, nil
}

// runtimeDirs 返回 profile 的运行时数据目录。
//
// 迁移来的 legacy default（profiles/default 生效但旧 <root>/config.json 仍在）
// 沿用 Root：改造前 control_sync.token / control_sync.db 就放在那里，换成
// profiles/default/ 会让现有 edge 掉同步、controller 换 token。
func (s *Store) runtimeDirs(name string) (stateDir, tokenDir string) {
	if name == DefaultName {
		legacyDefault := false
		if state, err := s.LoadState(); err == nil {
			legacyDefault = state.LegacyDefault
		}
		// 标记缺失时沿用旧的文件存在性判断：已经迁移、但没有标记的实例行为不变。
		if !legacyDefault {
			if _, err := os.Stat(filepath.Join(s.Root, ConfigFileName)); err == nil {
				legacyDefault = true
			}
		}
		if legacyDefault {
			return s.Root, s.Root
		}
	}
	dir := s.ProfileDir(name)
	return dir, dir
}

// EnsureMigrated 在「没有 active-profile 且旧 <root>/config.json 存在」时执行一次迁移：
// 复制旧配置到 profiles/default/config.json（保留权限），并原子写 active-profile=default。
// 已有 active-profile 时绝不迁移、绝不覆盖。旧文件保留。
func (s *Store) EnsureMigrated() error {
	return s.withStateLock(s.ensureMigratedLocked)
}

func (s *Store) ensureMigratedLocked() error {
	if _, active, err := s.activeName(); err != nil {
		return err
	} else if active {
		return nil
	}
	legacy := filepath.Join(s.Root, ConfigFileName)
	info, err := os.Stat(legacy)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("profile: stat legacy %s: %w", legacy, err)
	}
	dest := s.ConfigPath(DefaultName)
	// 用户已经手工建了 profiles/default/config.json 时，以用户文件优先：
	// legacy 只用于「还没有 default」的首次迁移，绝不覆盖。
	if _, statErr := os.Stat(dest); errors.Is(statErr, os.ErrNotExist) {
		payload, readErr := os.ReadFile(legacy)
		if readErr != nil {
			return fmt.Errorf("profile: read legacy %s: %w", legacy, readErr)
		}
		mode := info.Mode().Perm()
		if mode == 0 {
			mode = 0o600
		}
		if err := writeFileAtomic(dest, payload, mode); err != nil {
			return err
		}
	} else if statErr != nil {
		return fmt.Errorf("profile: stat %s: %w", dest, statErr)
	}
	// 迁移来的 default 必须在 state 里留标记：旧 config.json 被删掉后，
	// runtimeDirs 仍要沿用 Root（token / control_sync.db 的原位置）。
	state, err := s.loadStateForMutation()
	if err != nil {
		return err
	}
	if !state.LegacyDefault {
		state.LegacyDefault = true
		if err := s.saveState(state); err != nil {
			return err
		}
	}
	return s.writeActive(DefaultName)
}

// List 列出 profiles/ 下所有合法 profile；尚未迁移时补一条 legacy default。
func (s *Store) List() ([]Profile, error) {
	entries, err := os.ReadDir(s.ProfilesDir())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("profile: read %s: %w", s.ProfilesDir(), err)
	}
	activeName, hasActive, err := s.activeName()
	if err != nil {
		return nil, err
	}
	state, err := s.LoadState()
	if err != nil {
		return nil, err
	}
	var profiles []Profile
	sawDefault := false
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if ValidateName(name) != nil {
			continue
		}
		if name == DefaultName {
			sawDefault = true
		}
		p := s.inspect(name, state)
		p.Active = hasActive && name == activeName
		profiles = append(profiles, p)
	}
	if !sawDefault {
		legacy := filepath.Join(s.Root, ConfigFileName)
		if _, statErr := os.Stat(legacy); statErr == nil {
			p := inspectPath(DefaultName, legacy, state)
			p.Legacy = true
			p.Active = !hasActive
			profiles = append(profiles, p)
		}
	}
	sort.Slice(profiles, func(i, j int) bool { return profiles[i].Name < profiles[j].Name })
	return profiles, nil
}

// Status 返回指定 profile 的完整状态；name 为空时取当前 active（无指针取 default）。
func (s *Store) Status(name string) (Status, error) {
	activeName, hasActive, err := s.activeName()
	if err != nil {
		return Status{}, err
	}
	if strings.TrimSpace(name) == "" {
		name = activeName
		if !hasActive {
			name = DefaultName
		}
	}
	if err := ValidateName(name); err != nil {
		return Status{}, err
	}
	state, err := s.LoadState()
	if err != nil {
		return Status{}, err
	}
	path := s.ConfigPath(name)
	if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) && name == DefaultName {
		legacy := filepath.Join(s.Root, ConfigFileName)
		if _, legacyErr := os.Stat(legacy); legacyErr == nil {
			path = legacy
		}
	}
	p := inspectPath(name, path, state)
	p.Active = hasActive && name == activeName
	return Status{Profile: p, State: state, ActiveName: activeName}, nil
}

// Activate 校验并原子写 active-profile；不重启服务，由调用方提示 restart_required。
func (s *Store) Activate(name string) error {
	name = strings.TrimSpace(name)
	if err := ValidateName(name); err != nil {
		return err
	}
	return s.withStateLock(func() error {
		if _, err := os.Stat(s.ConfigPath(name)); errors.Is(err, os.ErrNotExist) {
			// 允许先激活 default：旧 config.json 尚在时先迁移。
			if name == DefaultName {
				if err := s.ensureMigratedLocked(); err != nil {
					return err
				}
			}
			if _, err := os.Stat(s.ConfigPath(name)); err != nil {
				return fmt.Errorf("profile %q 不存在: %w", name, err)
			}
		} else if err != nil {
			return fmt.Errorf("profile %q 不可用: %w", name, err)
		}
		if err := s.Validate(name); err != nil {
			return fmt.Errorf("profile %q 校验失败: %w", name, err)
		}
		state, err := s.loadStateForMutation()
		if err != nil {
			return err
		}
		if state.LastGoodProfile != "" && state.LastGoodProfile != name {
			state.PreviousGoodProfile = state.LastGoodProfile
		}
		state.PendingProfile = ""
		state.PendingAt = ""
		// active 指针与 state 必须落在同一临界区，避免并发 Rollback / Activate
		// 把两者写成互相矛盾的组合。
		if err := s.saveState(state); err != nil {
			return err
		}
		return s.writeActive(name)
	})
}

// Validate 显式校验命名 profile（P1-A 宽松档：未配对的 edge 允许启动）。
// 未知 role 报错，不依赖 nodeinfo.Normalize 的回落。尚未迁移的 legacy default
// 直接校验 <root>/config.json。
func (s *Store) Validate(name string) error {
	if err := ValidateName(name); err != nil {
		return err
	}
	_, err := roleForFile(s.validationPath(name))
	return err
}

// ValidatePaired 是已配对运行时的严格校验：edge 必须已有 instance_id/primary_url。
func (s *Store) ValidatePaired(name string) error {
	if err := ValidateName(name); err != nil {
		return err
	}
	_, _, err := analyzeFile(s.validationPath(name), true)
	return err
}

// validationPath 对尚未迁移的 legacy default 回落到 <root>/config.json。
func (s *Store) validationPath(name string) string {
	path := s.ConfigPath(name)
	if name != DefaultName {
		return path
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		legacy := filepath.Join(s.Root, ConfigFileName)
		if _, legacyErr := os.Stat(legacy); legacyErr == nil {
			return legacy
		}
	}
	return path
}

// ValidateFile 校验任意一份 config.json（显式 -config 或 legacy），宽松档。
func ValidateFile(path string) error {
	_, err := roleForFile(path)
	return err
}

// ValidateFilePaired 是 ValidateFile 的严格档。
func ValidateFilePaired(path string) error {
	_, _, err := analyzeFile(path, true)
	return err
}

// LoadState 读取全局状态；文件不存在返回零值。
func (s *Store) LoadState() (State, error) {
	payload, err := os.ReadFile(s.StatePath())
	if errors.Is(err, os.ErrNotExist) {
		return State{}, nil
	}
	if err != nil {
		return State{}, fmt.Errorf("profile: read %s: %w", s.StatePath(), err)
	}
	var state State
	if err := json.Unmarshal(payload, &state); err != nil {
		return State{}, fmt.Errorf("profile: decode %s: %w", s.StatePath(), err)
	}
	return state, nil
}

// MarkBootAttempt 在进程启动、读配置之前调用：写 pending_*。
func (s *Store) MarkBootAttempt(name string) error {
	name = strings.TrimSpace(name)
	if err := ValidateName(name); err != nil {
		return err
	}
	return s.withStateLock(func() error {
		state, err := s.loadStateForMutation()
		if err != nil {
			return err
		}
		state.PendingProfile = name
		state.PendingAt = nowRFC3339()
		return s.saveState(state)
	})
}

// MarkGood 在 ready 回调里调用：记 last good 并清 pending。
func (s *Store) MarkGood(name string) error {
	name = strings.TrimSpace(name)
	if err := ValidateName(name); err != nil {
		return err
	}
	return s.withStateLock(func() error {
		state, err := s.loadStateForMutation()
		if err != nil {
			return err
		}
		state.LastGoodProfile = name
		state.LastGoodAt = nowRFC3339()
		state.PendingProfile = ""
		state.PendingAt = ""
		return s.saveState(state)
	})
}

// MarkFailure 记录失败原因并清 pending。
func (s *Store) MarkFailure(name string, cause error) error {
	name = strings.TrimSpace(name)
	if err := ValidateName(name); err != nil {
		return err
	}
	return s.withStateLock(func() error {
		state, err := s.loadStateForMutation()
		if err != nil {
			return err
		}
		if cause != nil {
			state.LastError = cause.Error()
		}
		state.PendingProfile = ""
		state.PendingAt = ""
		return s.saveState(state)
	})
}

// MarkFailureAndRollback 把「记失败 + 清 pending + 改 active 指针」放在同一个
// 临界区里，避免失败处理和另一个进程的 Rollback/Activate 交错出矛盾状态。
func (s *Store) MarkFailureAndRollback(name string, cause error) (string, error) {
	name = strings.TrimSpace(name)
	if err := ValidateName(name); err != nil {
		return "", err
	}
	target := ""
	err := s.withStateLock(func() error {
		state, loadErr := s.loadStateForMutation()
		if loadErr != nil {
			return loadErr
		}
		if cause != nil {
			state.LastError = cause.Error()
		}
		state.PendingProfile = ""
		state.PendingAt = ""
		if err := s.saveState(state); err != nil {
			return err
		}
		target = s.rollbackTargetFromState(name, state)
		if target == "" {
			return nil
		}
		return s.writeActive(target)
	})
	return target, err
}

// RollbackTarget 返回应回退到的 profile：优先 previous_good_profile，其次 last good，
// 两者都必须 ValidateFile 通过；都不可用时扫 profiles/*/config.json 找合法且非
// 当前失败者的兜底。返回空表示确实没有可用目标。
func (s *Store) RollbackTarget(failedName string) string {
	target := ""
	_ = s.withStateLock(func() error {
		state, err := s.loadStateForMutation()
		if err != nil {
			return err
		}
		target = s.rollbackTargetFromState(failedName, state)
		return nil
	})
	return target
}

func (s *Store) rollbackTargetFromState(failedName string, state State) string {
	configValid := func(name string) bool {
		return name != "" && ValidateName(name) == nil && ValidateFile(s.ConfigPath(name)) == nil
	}
	valid := func(name string) bool {
		return name != "" && name != failedName && configValid(name)
	}
	if valid(state.PreviousGoodProfile) {
		return state.PreviousGoodProfile
	}
	if valid(state.LastGoodProfile) {
		return state.LastGoodProfile
	}
	// 记录里的候选本身就是合法配置、只是恰好等于失败者时，保持「不回退到自己」
	// 的既有语义，不要拿一个从未 healthy 过的 profile 冒充兜底。
	if configValid(state.PreviousGoodProfile) || configValid(state.LastGoodProfile) {
		return ""
	}
	// 记录里的候选全坏（文件缺失/损坏/角色非法）：扫目录兜底。
	// last_known_good 的优先，其余按名字排序，结果稳定）。
	entries, err := os.ReadDir(s.ProfilesDir())
	if err != nil {
		return ""
	}
	type candidate struct {
		name      string
		applied   time.Time
		knownGood bool
	}
	var candidates []candidate
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !valid(name) {
			continue
		}
		c := candidate{name: name}
		if legacy, lerr := readLegacyProfileState(filepath.Join(s.ProfileDir(name), StateFileName)); lerr == nil && legacy.LastKnownGood {
			c.knownGood = true
			c.applied, _ = time.Parse(time.RFC3339, legacy.AppliedAt)
		}
		candidates = append(candidates, c)
	}
	if len(candidates) == 0 {
		return ""
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].knownGood != candidates[j].knownGood {
			return candidates[i].knownGood
		}
		if candidates[i].knownGood {
			if !candidates[i].applied.Equal(candidates[j].applied) {
				return candidates[i].applied.After(candidates[j].applied)
			}
		}
		return candidates[i].name < candidates[j].name
	})
	return candidates[0].name
}

// Rollback 在 RollbackTarget 非空时把 active-profile 写成目标并返回目标名；
// 没有目标时不动、返回空。
func (s *Store) Rollback() (string, error) {
	target := ""
	err := s.withStateLock(func() error {
		active, _, err := s.activeName()
		if err != nil {
			return err
		}
		state, err := s.loadStateForMutation()
		if err != nil {
			return err
		}
		target = s.rollbackTargetFromState(active, state)
		if target == "" {
			return nil
		}
		return s.writeActive(target)
	})
	return target, err
}

// CheckPendingStale 判断上次启动是否没进入 ready：pending 超过 grace（默认 90s）
// 返回该 profile 名，否则返回空。
func (s *Store) CheckPendingStale(now time.Time, grace time.Duration) string {
	state, err := s.LoadState()
	if err != nil || state.PendingProfile == "" {
		return ""
	}
	if grace <= 0 {
		grace = DefaultPendingGrace
	}
	pendingAt, err := time.Parse(time.RFC3339, state.PendingAt)
	if err != nil {
		return ""
	}
	if now.Sub(pendingAt) > grace {
		return state.PendingProfile
	}
	return ""
}

// --- 内部实现 ---

// loadStateAfterHook 只在并发测试里注入，用来放大「读-改-写」窗口；生产恒 nil。
var loadStateAfterHook func()

// withStateLock 是状态写入的唯一入口。闭包里只能调用 *Locked / raw 版本的
// 读写；重复调用公开方法会再次加锁，可能死锁。
func (s *Store) withStateLock(fn func() error) error {
	unlock, err := lockStateFile(s.StatePath())
	if err != nil {
		return err
	}
	defer unlock()
	return fn()
}

func (s *Store) loadStateForMutation() (State, error) {
	state, err := s.LoadState()
	if loadStateAfterHook != nil {
		loadStateAfterHook()
	}
	return state, err
}

type legacyProfileState struct {
	LastKnownGood bool   `json:"last_known_good"`
	LastError     string `json:"last_error"`
	AppliedAt     string `json:"applied_at"`
}

func readLegacyProfileState(path string) (legacyProfileState, error) {
	payload, err := os.ReadFile(path)
	if err != nil {
		return legacyProfileState{}, err
	}
	var state legacyProfileState
	if err := json.Unmarshal(payload, &state); err != nil {
		return legacyProfileState{}, err
	}
	return state, nil
}

func (s *Store) activeName() (string, bool, error) {
	payload, err := os.ReadFile(s.ActivePath())
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("profile: read %s: %w", s.ActivePath(), err)
	}
	name := strings.TrimSpace(string(payload))
	if name == "" {
		return "", false, nil
	}
	return name, true, nil
}

func (s *Store) writeActive(name string) error {
	if err := ValidateName(name); err != nil {
		return err
	}
	return writeFileAtomic(s.ActivePath(), []byte(strings.TrimSpace(name)+"\n"), 0o600)
}

func (s *Store) saveState(state State) error {
	payload, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	return writeFileAtomic(s.StatePath(), payload, 0o600)
}

func (s *Store) inspect(name string, state State) Profile {
	return inspectPath(name, s.ConfigPath(name), state)
}

func inspectPath(name, path string, state State) Profile {
	p := Profile{Name: name, ConfigPath: path, Dir: filepath.Dir(path)}
	if role, warnings, err := analyzeFile(path, false); err == nil {
		p.Role = role
		p.Valid = true
		p.Warnings = warnings
	}
	p.LastGood = state.LastGoodProfile == name
	p.Pending = state.PendingProfile == name
	return p
}

func nowRFC3339() string {
	return time.Now().UTC().Format(time.RFC3339)
}

// writeFileAtomic 写同目录临时文件后 rename；目录 0700、文件用指定权限。
func writeFileAtomic(path string, payload []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("profile: create %s: %w", dir, err)
	}
	if mode == 0 {
		mode = 0o600
	}
	tmp, err := os.CreateTemp(dir, ".tmp-"+filepath.Base(path)+"-*")
	if err != nil {
		return fmt.Errorf("profile: create temp for %s: %w", path, err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("profile: write %s: %w", path, err)
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("profile: chmod %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("profile: close temp for %s: %w", path, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return fmt.Errorf("profile: replace %s: %w", path, err)
	}
	return nil
}
