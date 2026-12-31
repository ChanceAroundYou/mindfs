package mindfs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Project Router 3a 消费接线（G-WTQ）：项目主对话用户消息进入 2a 上下文锁后，
// 先按消息 ID 从库核实原文/附件/来源与权威上下文，授权、提示词和入参全部通过
// 后才把 3a received 收据按原请求号标为 consumed，并发起模型调用。同一消息
// 重复或并发进入只允许一次模型调用；已消费后结果未知不自动重调。
var (
	ErrProjectDialogMessageNotFound = errors.New("project dialog: stored message not found")
	ErrProjectDialogMessageMismatch = errors.New("project dialog: message does not match stored record")
	ErrProjectDialogAlreadyConsumed = errors.New("project dialog: message already consumed")
)

// prepareProjectDialogTurn 在上下文回合锁内准备项目对话：校验库中原文与权威
// 上下文一致，执行只读授权与提示词构造，最后为用户消息消费收据。任何前置
// 校验失败都不消费，可在修复后重试；消费后的回合结果未知，不得自动重调。
func (rs *RouterService) prepareProjectDialogTurn(ctx context.Context, turn *ProjectContextTurn,
	c ProjectContext, in *ProjectContextRunInput) (bool, error) {
	if rs == nil || rs.service == nil || in == nil || in.dialog == nil {
		return false, errors.New("project dialog: message required")
	}
	msg, err := rs.service.loadCanonicalProjectDialogMessage(ctx, c, *in.dialog)
	if err != nil {
		return false, err
	}
	in.Tools, err = rs.service.projectDialogToolSpecs(ctx, turn, msg, in)
	if err != nil {
		return false, err
	}
	var planBefore *ProjectPlan
	if msg.Origin == ProjectDialogOriginUser && msg.Source == "workspace" && msg.Timeline == "project-main" {
		store, e := rs.service.taskStore(c.RootID)
		if e != nil {
			return false, e
		}
		p, e := store.ProjectPlan(ctx, c)
		if e != nil {
			return false, e
		}
		planBefore = &p
	}
	promptMsg := msg
	if in.dialogEventBody != "" {
		promptMsg.Body = in.dialogEventBody
	}
	env, prompt, userSequence, err := rs.service.projectDialogTurnPrompt(ctx, promptMsg)
	if err != nil {
		return false, err
	}
	turn.userSequence = userSequence
	in.dialogPlan = planBefore
	if msg.Origin == ProjectDialogOriginUser {
		requestID := projectDialogInboxRequestID(msg.ID)
		if err := rs.service.consumeProjectDialogReceipt(ctx, c, msg, requestID, requestID); err != nil {
			return false, err
		}
	} else if requestID, ok := projectTaskEventRequestID(msg); ok {
		if err := rs.service.verifyProjectTaskEventReceipt(ctx, msg, requestID); err != nil {
			return false, err
		}
		turnID := "dialog:" + msg.ID
		if turn != nil && strings.TrimSpace(turn.TurnID) != "" {
			turnID = turn.TurnID
		}
		if err := rs.service.consumeProjectedDialogReceipt(ctx, c, msg, requestID, turnID, in.dialogEventBody); err != nil {
			return false, err
		}
	} else if requestID, ok := projectSessionReviewEventRequestID(msg); ok {
		// Review replies are internal events too: verify the receipt against
		// the stored message, then consume it under the real turn ID. No user
		// process tracking happens for event origins.
		if err := rs.service.verifyProjectSessionReviewEventReceipt(ctx, msg, requestID); err != nil {
			return false, err
		}
		turnID := "dialog:" + msg.ID
		if turn != nil && strings.TrimSpace(turn.TurnID) != "" {
			turnID = turn.TurnID
		}
		if err := rs.service.consumeProjectDialogReceipt(ctx, c, msg, requestID, turnID); err != nil {
			return false, err
		}
	}
	*in.dialog = msg
	in.Prompt = prompt
	return env.BusinessOpening != "", nil
}

// loadCanonicalProjectDialogMessage 以数据库原文为准：调用方传参与库中原文、
// 附件、来源或上下文不一致时拒绝，不用调用方字段替代已保存内容。
func (s *Service) loadCanonicalProjectDialogMessage(ctx context.Context,
	c ProjectContext, caller ProjectDialogMessage) (ProjectDialogMessage, error) {
	id := strings.TrimSpace(caller.ID)
	if id == "" {
		return ProjectDialogMessage{}, fmt.Errorf("%w: message id required", ErrProjectDialogMessageMismatch)
	}
	store, err := s.taskStore(c.RootID)
	if err != nil {
		return ProjectDialogMessage{}, err
	}
	if err := ensureProjectDialogSchema(ctx, store.db); err != nil {
		return ProjectDialogMessage{}, err
	}
	stored, err := scanProjectDialogMessage(store.db.QueryRowContext(ctx,
		projectDialogSelect+` WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectDialogMessage{}, fmt.Errorf("%w: %s", ErrProjectDialogMessageNotFound, id)
	}
	if err != nil {
		return ProjectDialogMessage{}, fmt.Errorf("project dialog: load stored message: %w", err)
	}
	if stored.RootID != c.RootID || stored.ProjectID != c.ProjectID || stored.ContextKey != c.ContextKey {
		return ProjectDialogMessage{}, fmt.Errorf("%w: %s context differs from authoritative project context",
			ErrProjectDialogMessageMismatch, id)
	}
	if !projectDialogCallerMatchesStored(stored, caller) {
		return ProjectDialogMessage{}, fmt.Errorf("%w: %s", ErrProjectDialogMessageMismatch, id)
	}
	return stored, nil
}

func projectDialogCallerMatchesStored(stored, caller ProjectDialogMessage) bool {
	contextKey := strings.TrimSpace(caller.ContextKey)
	if contextKey == "" {
		contextKey = ProjectMainContextKey
	}
	origin := strings.TrimSpace(caller.Origin)
	if origin == "" {
		origin = ProjectDialogOriginUser
	}
	ownerID := strings.TrimSpace(caller.OwnerID)
	attachments := caller.Attachments
	if stored.Source != "workspace" || stored.Timeline != "project-main" || stored.Origin != ProjectDialogOriginUser {
		attachments = normalizeProjectDialogAttachments(attachments)
	}
	return strings.TrimSpace(caller.ID) == stored.ID &&
		strings.TrimSpace(caller.RootID) == stored.RootID &&
		strings.TrimSpace(caller.ProjectID) == stored.ProjectID &&
		contextKey == stored.ContextKey &&
		(ownerID == "" || ownerID == stored.OwnerID) &&
		caller.Sequence == stored.Sequence &&
		strings.TrimSpace(caller.ReplyID) == stored.ReplyID &&
		strings.TrimSpace(caller.ReplyToID) == stored.ReplyToID &&
		strings.TrimSpace(caller.ClientMessageID) == stored.ClientMessageID &&
		caller.Body == stored.Body &&
		origin == stored.Origin &&
		strings.TrimSpace(caller.Source) == stored.Source &&
		strings.TrimSpace(caller.Timeline) == stored.Timeline &&
		slices.Equal(attachments, stored.Attachments)
}

// consumeProjectDialogReceipt 复用 3a 收件层把原请求号标 consumed：目标组织
// 字段来自权威上下文，TaskID 恒空；用户消息的 turn 沿用请求号，内部事件使用
// 实际回合 ID。已消费/已处理明确返回可识别错误且不重调。
func (s *Service) consumeProjectDialogReceipt(ctx context.Context, c ProjectContext,
	msg ProjectDialogMessage, requestID, turnID string) error {
	return s.consumeProjectedDialogReceipt(ctx, c, msg, requestID, turnID, "")
}

var errProjectProjectionChanged = errors.New("project dialog: facts changed during prompt preparation")

func (s *Service) consumeProjectedDialogReceipt(ctx context.Context, c ProjectContext, msg ProjectDialogMessage, requestID, turnID, body string) error {
	store, err := s.taskStore(c.RootID)
	if err != nil {
		return err
	}
	inbox := store.ProjectInbox()
	return writeDialogReceipt(ctx, inbox, func(tx *sql.Tx) error {
		receipt, changed, err := inbox.WithTx(tx).Consume(ctx, ProjectInboxConsume{
			RequestID: requestID,
			TurnID:    turnID,
			Target: ProjectInboxTarget{
				RootID:         c.RootID,
				ProjectID:      c.ProjectID,
				SessionKey:     c.SessionKey,
				BindingVersion: c.Revision,
			},
		})
		if err != nil {
			return fmt.Errorf("project dialog: consume receipt: %w", err)
		}
		if !changed {
			return fmt.Errorf("%w: %s state=%s", ErrProjectDialogAlreadyConsumed, requestID, receipt.State)
		}
		if receipt.State != ProjectInboxConsumed || receipt.TurnID != turnID || receipt.RequestID != requestID {
			return fmt.Errorf("project dialog: unexpected receipt after consume: turn=%q state=%s",
				receipt.TurnID, receipt.State)
		}
		// The prompt may take time to build. Roll back consumption if the
		// eligible subset changed so the dispatcher can rebuild it from disk.
		if body != "" && !strings.HasPrefix(requestID, projectDeferredRequestPrefix) {
			row, err := loadProjectInboxRow(ctx, tx, requestID)
			if err != nil {
				return err
			}
			if err = projectTaskEventBindingMatches(row, msg, c); err != nil {
				return err
			}
			p, err := parseProjectTaskEventPayload(row.payloadJSON)
			if err != nil {
				return err
			}
			current, err := projectTaskEventProjectionFor(ctx, tx, c.RootID, s.ApprovalUser(), requestID, p.Events)
			if err != nil {
				return err
			}
			if len(current) == 0 || projectTaskEventBody(current) != body {
				return errProjectProjectionChanged
			}
			if err = restoreFilteredWakeCursors(ctx, tx, requestID, p.Events, current); err != nil {
				return err
			}
		}
		if msg.Origin == ProjectDialogOriginUser {
			if err := trackDialogProcess(ctx, tx, c, requestID); err != nil {
				return fmt.Errorf("project dialog: record original process: %w", err)
			}
		}
		return nil
	})
}
