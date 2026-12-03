// Package promptstore 是提示词库的叶子实现：只依赖标准库与 config 包。
//
// 从 api/usecase 提出来的原因：controlsync 的提示词同步只需要这组读写操作，
// 却因为实现嵌在 usecase 里而整包反向依赖应用层。实现本身与 HTTP/WS、
// 账户路由无关，放在叶子包后 usecase 与 controlsync 都直接依赖它。
package promptstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	configpkg "mindfs/server/internal/config"
)

// maxItems 与历史行为一致：超出时 Append 挤掉最旧的一条，SetItem 直接报错。
const maxItems = 50

// Store 是一条 prompts.json 文件的读写端点。零值不可用，用 New/NewAt/Open 构造。
type Store struct {
	mu       sync.RWMutex
	filePath string
}

// New 在默认（单账户）配置目录打开提示词库。
func New() (*Store, error) {
	configDir, err := configpkg.MindFSConfigDir()
	if err != nil {
		return nil, err
	}
	return NewAt(configDir)
}

// NewAt 把提示词库放在指定目录（多账户：每个账户一套）。
func NewAt(configDir string) (*Store, error) {
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		return nil, err
	}
	return &Store{filePath: filepath.Join(configDir, "prompts.json")}, nil
}

// Open 按账户配置目录打开提示词库；目录为空落回默认（单账户）路径。
func Open(configDir string) (*Store, error) {
	if strings.TrimSpace(configDir) == "" {
		return New()
	}
	return NewAt(configDir)
}

func (s *Store) Load() ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.loadLocked()
}

func (s *Store) Search(ctx context.Context, query string, limit int) ([]string, error) {
	items, err := s.Load()
	if err != nil {
		return nil, err
	}
	query = strings.ToLower(strings.TrimSpace(query))
	matches := make([]string, 0, len(items))
	for i := len(items) - 1; i >= 0; i-- {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}
		item := strings.TrimSpace(items[i])
		if item == "" || !matchName(item, query) {
			continue
		}
		matches = append(matches, item)
		if limit > 0 && len(matches) >= limit {
			break
		}
	}
	return matches, nil
}

func (s *Store) Append(text string) ([]string, error) {
	normalized := strings.TrimSpace(text)
	if normalized == "" {
		return nil, errors.New("prompt text required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	items, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	next := make([]string, 0, len(items)+1)
	for _, item := range items {
		if strings.TrimSpace(item) == "" || item == normalized {
			continue
		}
		next = append(next, item)
	}
	next = append(next, normalized)
	if len(next) > maxItems {
		next = next[len(next)-maxItems:]
	}
	if err := s.saveLocked(next); err != nil {
		return nil, err
	}
	return append([]string(nil), next...), nil
}

func (s *Store) Delete(text string) ([]string, error) {
	normalized := strings.TrimSpace(text)
	if normalized == "" {
		return nil, errors.New("prompt text required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	items, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	next := make([]string, 0, len(items))
	for _, item := range items {
		if item != normalized {
			next = append(next, item)
		}
	}
	if err := s.saveLocked(next); err != nil {
		return nil, err
	}
	return append([]string(nil), next...), nil
}

// SetItem 按「在 / 不在」收敛一条提示词：present=true 时缺则追加，present=false 时删除。
//
// 与 Append 的差别只有一处，但很关键：满 50 条时**报错**而不是悄悄挤掉最旧的一条。
// 同步内核要的是「要么落下去，要么明确失败」—— 静默丢弃会让远端那条记录在下一轮比对
// 里重新出现，来回刷成永动机。
func (s *Store) SetItem(text string, present bool) error {
	normalized := strings.TrimSpace(text)
	if normalized == "" {
		return errors.New("prompt text required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	items, err := s.loadLocked()
	if err != nil {
		return err
	}
	next := make([]string, 0, len(items)+1)
	found := false
	for _, item := range items {
		if item == normalized {
			found = true
			continue
		}
		next = append(next, item)
	}
	if !present {
		if !found {
			return nil
		}
		return s.saveLocked(next)
	}
	if found {
		return nil
	}
	if len(next) >= maxItems {
		return fmt.Errorf("prompt store full: %d items", maxItems)
	}
	next = append(next, normalized)
	return s.saveLocked(next)
}

func (s *Store) loadLocked() ([]string, error) {
	if s == nil {
		return nil, errors.New("prompt store not configured")
	}
	payload, err := os.ReadFile(s.filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return []string{}, nil
		}
		return nil, err
	}
	var items []string
	if err := json.Unmarshal(payload, &items); err != nil {
		return nil, err
	}
	next := make([]string, 0, len(items))
	for _, item := range items {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" {
			continue
		}
		next = append(next, trimmed)
	}
	if len(next) > maxItems {
		next = next[len(next)-maxItems:]
	}
	return next, nil
}

func (s *Store) saveLocked(items []string) error {
	payload, err := json.MarshalIndent(items, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.filePath, payload, 0o644)
}

// matchName 与旧的 matchesCandidateName 语义一致：空查询全命中，否则大小写不敏感包含。
func matchName(name, query string) bool {
	if query == "" {
		return true
	}
	lower := strings.ToLower(name)
	return strings.HasPrefix(lower, query) || strings.Contains(lower, query)
}
