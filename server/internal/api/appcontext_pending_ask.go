package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"strings"

	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/kanban"
)

// ClaimSessionQuestionAnswer 在把用户/路由答案交给 agent 前领取统一 PendingAsk。
// 没有对应待办的纯聊天会话（Managed=false）沿用旧路径。
func (s *AppContext) ClaimSessionQuestionAnswer(
	ctx context.Context, rootID, sessionKey, toolCallID string,
	answers map[string]string, actor string,
) (usecase.PendingQuestionClaim, error) {
	rootID, err := s.resolvePendingAskRoot(ctx, rootID, sessionKey)
	if err != nil {
		return usecase.PendingQuestionClaim{}, err
	}
	store, err := s.pendingAskStoreForRoot(rootID)
	if err != nil || store == nil {
		return usecase.PendingQuestionClaim{}, nil
	}
	ask, err := store.GetPendingAskByToolCall(ctx, sessionKey, toolCallID)
	if errors.Is(err, kanban.ErrPendingAskNotFound) {
		return usecase.PendingQuestionClaim{}, nil
	}
	if err != nil {
		return usecase.PendingQuestionClaim{}, err
	}
	claim := usecase.PendingQuestionClaim{Managed: true, AskID: ask.ID}
	if ask.Status == kanban.PendingAskStatusDelivered {
		claim.AlreadyDelivered = true
		return claim, nil
	}
	if ask.Status != kanban.PendingAskStatusPending {
		return usecase.PendingQuestionClaim{}, fmt.Errorf("%w: status %s", kanban.ErrPendingAskAlreadyClaimed, ask.Status)
	}
	role, err := pendingAskActorRole(actor)
	if err != nil {
		return usecase.PendingQuestionClaim{}, err
	}
	converted, err := kanban.PendingAskAnswerFromLiveAnswers(ask, answers)
	if err != nil {
		return usecase.PendingQuestionClaim{}, err
	}
	token, err := newPendingAskClaimToken()
	if err != nil {
		return usecase.PendingQuestionClaim{}, err
	}
	claimed, err := store.ClaimQuestionAnswer(ctx, ask.ID, kanban.PendingAskAnswerClaim{
		Answers: converted, AnsweredBy: role, ClaimToken: token,
	})
	if err != nil {
		return usecase.PendingQuestionClaim{}, err
	}
	claim.ClaimToken = claimed.AnswerClaimToken
	return claim, nil
}

// AcknowledgeSessionQuestionAnswer 在答案成功投进会话后把待办推进到 delivered。
func (s *AppContext) AcknowledgeSessionQuestionAnswer(
	ctx context.Context, rootID string, claim usecase.PendingQuestionClaim,
	sessionKey, toolCallID string,
) error {
	if !claim.Managed || claim.AskID == "" {
		return nil
	}
	rootID, err := s.resolvePendingAskRoot(ctx, rootID, sessionKey)
	if err != nil {
		return err
	}
	store, err := s.pendingAskStoreForRoot(rootID)
	if err != nil || store == nil {
		return errors.New("pending ask store unavailable")
	}
	_, err = store.AcknowledgeAnswerDelivered(ctx, claim.AskID, kanban.PendingAskDeliveryAck{
		ClaimToken: claim.ClaimToken, SessionKey: sessionKey, ToolCallID: toolCallID,
	})
	return err
}

// ReleaseSessionQuestionAnswer 在投递失败时把领取放回 pending，允许稍后重答。
func (s *AppContext) ReleaseSessionQuestionAnswer(ctx context.Context, rootID string, claim usecase.PendingQuestionClaim) {
	if !claim.Managed || claim.AskID == "" {
		return
	}
	store, err := s.pendingAskStoreForRoot(rootID)
	if err != nil || store == nil {
		log.Printf("[kanban] pending ask release skipped root=%s ask=%s store=%v", rootID, claim.AskID, err)
		return
	}
	if _, err := store.ReleaseQuestionAnswerClaim(ctx, claim.AskID, claim.ClaimToken); err != nil {
		log.Printf("[kanban] pending ask release failed root=%s ask=%s err=%v", rootID, claim.AskID, err)
	}
}

// DeliverNodeQuestionAnswer 实现 kanban.NodeQuestionDeliverer：把 Router 已领取
// 并转换好的答案交给等待中的节点会话。
func (s *AppContext) DeliverNodeQuestionAnswer(ctx context.Context, rootID, sessionKey, toolCallID string, answers map[string]string) error {
	rootID, err := s.resolvePendingAskRoot(ctx, rootID, sessionKey)
	if err != nil {
		return err
	}
	return usecase.DeliverSessionQuestionAnswer(ctx, s, rootID, sessionKey, toolCallID, answers)
}

func (s *AppContext) pendingAskStoreForRoot(rootID string) (*kanban.PendingAskStore, error) {
	if strings.TrimSpace(rootID) == "" {
		return nil, errors.New("root id required")
	}
	svc, err := s.GetKanbanService()
	if err != nil {
		return nil, err
	}
	return svc.PendingAskStoreForRoot(rootID)
}

// resolvePendingAskRoot 在调用方未带 root_id 时按会话反查所属 root；找不到返回
// 错误，避免把一个 root 的待办错记到另一个 root。
func (s *AppContext) resolvePendingAskRoot(ctx context.Context, rootID, sessionKey string) (string, error) {
	rootID = strings.TrimSpace(rootID)
	if rootID != "" {
		return rootID, nil
	}
	if s == nil {
		return "", errors.New("app context required")
	}
	for _, root := range s.ListRoots() {
		manager, err := s.GetSessionManager(root.ID)
		if err != nil {
			continue
		}
		if _, err := manager.Get(ctx, strings.TrimSpace(sessionKey), 0); err == nil {
			return root.ID, nil
		}
	}
	return "", errors.New("root id required for pending ask")
}

func pendingAskActorRole(actor string) (kanban.PendingAskActorRole, error) {
	switch strings.ToLower(strings.TrimSpace(actor)) {
	case "", "user":
		return kanban.PendingAskActorUser, nil
	case "router":
		return kanban.PendingAskActorRouter, nil
	case "controller":
		return kanban.PendingAskActorController, nil
	default:
		return "", fmt.Errorf("unknown pending ask actor %q", actor)
	}
}

func newPendingAskClaimToken() (string, error) {
	var buf [12]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf[:]), nil
}
