package profile

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var ErrProfileExists = errors.New("profile: target profile already exists")

// Install 原子安装一个命名 profile：配置与控制面 token 都落在 0700 目录里，
// token 文件固定 0600。已存在的非空 profile 绝不覆盖。
func (s *Store) Install(name string, config, token []byte) error {
	if s == nil || strings.TrimSpace(s.Root) == "" {
		return errors.New("profile: store root required")
	}
	if err := ValidateName(name); err != nil {
		return err
	}
	if len(strings.TrimSpace(string(config))) == 0 {
		return errors.New("profile: config is empty")
	}
	if len(token) == 0 {
		return errors.New("profile: control sync token is empty")
	}
	dir := s.ProfileDir(name)
	if _, err := os.Lstat(dir); err == nil {
		entries, readErr := os.ReadDir(dir)
		if readErr != nil {
			return fmt.Errorf("profile: inspect %s: %w", dir, readErr)
		}
		// 交接流程允许 profiles/<name>/.transfer 作为唯一的预置内容；
		// 其它任何文件都说明这是已存在的 profile，不能覆盖。
		for _, entry := range entries {
			if entry.Name() != ".transfer" {
				return fmt.Errorf("%w: %s", ErrProfileExists, name)
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("profile: stat %s: %w", dir, err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("profile: create %s: %w", dir, err)
	}
	configPath := filepath.Join(dir, "config.json")
	tokenPath := filepath.Join(dir, "control_sync.token")
	for _, path := range []string{configPath, tokenPath} {
		if _, err := os.Lstat(path); err == nil {
			return fmt.Errorf("%w: %s", ErrProfileExists, name)
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("profile: stat %s: %w", path, err)
		}
	}
	if err := writeFileAtomic(configPath, config, 0o600); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(configPath)
		}
	}()
	if err := writeFileAtomic(tokenPath, token, 0o600); err != nil {
		return err
	}
	if _, _, err := analyzeFile(configPath, true); err != nil {
		_ = os.Remove(tokenPath)
		return fmt.Errorf("profile: invalid installed config: %w", err)
	}
	committed = true
	return nil
}
