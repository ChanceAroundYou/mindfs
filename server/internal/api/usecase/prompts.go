package usecase

import (
	"context"
	"errors"
	"strings"

	"mindfs/server/internal/promptstore"
)

// promptStore 打开本账户的提示词库。读写实现已移到 leaf 包 promptstore，
// 让 controlsync 直接依赖它，不再为了一个 JSON 读写反向导入 usecase。
func (s *Service) promptStore() (*promptstore.Store, error) {
	return promptstore.Open(accountConfigDir(s.Registry))
}

type SavePromptInput struct {
	Text string
}

type SavePromptOutput struct {
	Items []string `json:"items"`
}

func (s *Service) SavePrompt(_ context.Context, in SavePromptInput) (SavePromptOutput, error) {
	if strings.TrimSpace(in.Text) == "" {
		return SavePromptOutput{}, errors.New("prompt text required")
	}
	store, err := s.promptStore()
	if err != nil {
		return SavePromptOutput{}, err
	}
	items, err := store.Append(in.Text)
	if err != nil {
		return SavePromptOutput{}, err
	}
	return SavePromptOutput{Items: items}, nil
}

type DeletePromptInput struct {
	Text string
}

type DeletePromptOutput struct {
	Items []string `json:"items"`
}

func (s *Service) DeletePrompt(_ context.Context, in DeletePromptInput) (DeletePromptOutput, error) {
	if strings.TrimSpace(in.Text) == "" {
		return DeletePromptOutput{}, errors.New("prompt text required")
	}
	store, err := s.promptStore()
	if err != nil {
		return DeletePromptOutput{}, err
	}
	items, err := store.Delete(in.Text)
	if err != nil {
		return DeletePromptOutput{}, err
	}
	return DeletePromptOutput{Items: items}, nil
}
