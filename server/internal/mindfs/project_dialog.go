package mindfs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	projectref "mindfs/server/internal/controlsync/projectref"
)

// Project Router 2b（G-WTQ）：项目主对话与多来源消息。
//
// 项目主对话不创建空 Task。消息独立落在 project_dialog_messages，只通过
// 2a 的 ProjectContext (project_id, context_key) 关联到同一负责人和上下文；
// 原文与附件引用按来源和输入顺序保存，去空白只用于非空校验。

const (
	ProjectDialogOriginUser             = "user_input"
	ProjectDialogOriginSourceBackground = "source_background"
	ProjectDialogOriginBusinessOpening  = "business_opening"
	ProjectDialogOriginTechnicalRebuild = "technical_rebuild"
	ProjectDialogOriginEvent            = "event"
	ProjectDialogOriginRepair           = "repair"
)

// ProjectDialogAttachment 是不可变的附件/引用描述。它不复制附件内容，只保留
// 来源、顺序和引用标识，供 Router 按原发送顺序核对。
type ProjectDialogAttachment struct {
	Order       int    `json:"order"`
	Kind        string `json:"kind,omitempty"`
	Name        string `json:"name,omitempty"`
	Source      string `json:"source,omitempty"`
	Ref         string `json:"ref,omitempty"`
	URL         string `json:"url,omitempty"`
	Path        string `json:"path,omitempty"`
	ContentType string `json:"content_type,omitempty"`
	Size        int64  `json:"size,omitempty"`
}

func normalizeProjectDialogAttachments(in []ProjectDialogAttachment) []ProjectDialogAttachment {
	if len(in) == 0 {
		return nil
	}
	out := make([]ProjectDialogAttachment, 0, len(in))
	for i, att := range in {
		att.Order = i + 1
		att.Kind = strings.TrimSpace(att.Kind)
		att.Name = strings.TrimSpace(att.Name)
		att.Source = strings.TrimSpace(att.Source)
		att.Ref = strings.TrimSpace(att.Ref)
		att.URL = strings.TrimSpace(att.URL)
		att.Path = strings.TrimSpace(att.Path)
		att.ContentType = strings.TrimSpace(att.ContentType)
		if att.Size < 0 {
			att.Size = 0
		}
		if att.Kind == "" && att.Ref == "" && att.URL == "" && att.Path == "" && att.Name == "" {
			continue
		}
		out = append(out, att)
	}
	return out
}

type ProjectDialogMessage struct {
	ID              string                    `json:"id"`
	RootID          string                    `json:"root_id"`
	ProjectID       string                    `json:"project_id"`
	ContextKey      string                    `json:"context_key"`
	OwnerID         string                    `json:"owner_id"`
	Sequence        int64                     `json:"sequence"`
	ReplyID         string                    `json:"reply_id"`
	ReplyToID       string                    `json:"reply_to_id,omitempty"`
	ClientMessageID string                    `json:"client_message_id,omitempty"`
	Body            string                    `json:"body"`
	Origin          string                    `json:"origin"`
	Source          string                    `json:"source,omitempty"`
	Timeline        string                    `json:"timeline,omitempty"`
	Attachments     []ProjectDialogAttachment `json:"attachments,omitempty"`
	State           string                    `json:"state"`
	CreatedAt       time.Time                 `json:"created_at"`
}

type ProjectDialogMessageInput struct {
	RootID          string
	Ref             projectref.ProjectRef
	ContextKey      string
	OwnerID         string
	Body            string
	ClientMessageID string
	ReplyID         string
	ReplyToID       string
	Origin          string
	Source          string
	Timeline        string
	Attachments     []ProjectDialogAttachment
}

func ensureProjectDialogSchema(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return errors.New("project dialog: store not initialized")
	}
	_, err := db.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS project_dialog_messages (
  id TEXT PRIMARY KEY,
  root_id TEXT NOT NULL,
  project_id TEXT NOT NULL,
  context_key TEXT NOT NULL,
  owner_id TEXT NOT NULL,
  seq INTEGER NOT NULL,
  reply_id TEXT NOT NULL,
  reply_to_id TEXT NOT NULL DEFAULT '',
  client_message_id TEXT NOT NULL DEFAULT '',
  body TEXT NOT NULL,
  origin TEXT NOT NULL,
  source TEXT NOT NULL DEFAULT '',
  timeline TEXT NOT NULL DEFAULT '',
  attachments_json TEXT NOT NULL DEFAULT '[]',
  state TEXT NOT NULL DEFAULT 'recorded',
  created_at TEXT NOT NULL,
  UNIQUE(root_id, project_id, context_key, seq),
  UNIQUE(root_id, project_id, context_key, reply_id)
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_project_dialog_client
  ON project_dialog_messages(root_id, project_id, context_key, client_message_id)
  WHERE client_message_id <> '';
CREATE INDEX IF NOT EXISTS idx_project_dialog_order
  ON project_dialog_messages(root_id, project_id, context_key, seq);
CREATE TABLE IF NOT EXISTS project_upload_proofs (
  message_id TEXT PRIMARY KEY, root_id TEXT NOT NULL, project_id TEXT NOT NULL,
  node_id TEXT NOT NULL, root_instance TEXT NOT NULL, revision INTEGER NOT NULL, owner_id TEXT NOT NULL,
  body_digest TEXT NOT NULL, proof_json TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS project_dialog_process (
  request_id TEXT PRIMARY KEY, host TEXT NOT NULL, pid INTEGER NOT NULL,
  node_id TEXT NOT NULL, root_instance TEXT NOT NULL, revision INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS project_dialog_context_state (
  root_id TEXT NOT NULL,
  project_id TEXT NOT NULL,
  context_key TEXT NOT NULL,
  business_opened INTEGER NOT NULL DEFAULT 0,
  technical_generation INTEGER NOT NULL DEFAULT 0,
  updated_at TEXT NOT NULL,
  PRIMARY KEY(root_id, project_id, context_key)
);`)
	if err != nil {
		return fmt.Errorf("project dialog: schema: %w", err)
	}
	return nil
}

// PostProjectDialogMessage 保存一条项目主对话原文（项目主对话不创建 Task）。
// 返回第二项 queued 表示本次新建；同一 client_message_id/ReplyID 重复投递返回
// 既有行。仅在该上下文显式启动了服务端消费时通知它。
func (s *Service) PostProjectDialogMessage(ctx context.Context, in ProjectDialogMessageInput) (ProjectDialogMessage, bool, error) {
	if s == nil {
		return ProjectDialogMessage{}, false, errors.New("mindfs service not initialized")
	}
	if strings.TrimSpace(in.Body) == "" {
		return ProjectDialogMessage{}, false, ErrEmptyActivityBody
	}
	rootID := strings.TrimSpace(in.RootID)
	if rootID == "" {
		return ProjectDialogMessage{}, false, errors.New("project dialog: root_id required")
	}
	ref := in.Ref
	ref.ProjectID = strings.TrimSpace(ref.ProjectID)
	ref.NodeID = strings.TrimSpace(ref.NodeID)
	if supplied := strings.TrimSpace(ref.RootID); supplied != "" && supplied != rootID {
		return ProjectDialogMessage{}, false, ErrProjectInboxTargetMismatch
	}
	ref.RootID = rootID
	ref.RootInstance = strings.TrimSpace(ref.RootInstance)
	if err := validateProjectRef(ref); err != nil {
		return ProjectDialogMessage{}, false, err
	}
	contextKey := strings.TrimSpace(in.ContextKey)
	if contextKey == "" {
		contextKey = ProjectMainContextKey
	}
	ownerID := strings.TrimSpace(in.OwnerID)
	if ownerID == "" {
		ownerID = ProjectMainContextKey
	}
	context, found, err := s.ResolveProjectContext(ctx, rootID, ref.ProjectID, contextKey)
	if err != nil {
		return ProjectDialogMessage{}, false, err
	}
	if !found {
		context, err = s.EnsureProjectContext(ctx, EnsureProjectContextInput{
			RootID: rootID, Ref: ref, ContextKey: contextKey, OwnerID: ownerID,
		})
		if err != nil {
			return ProjectDialogMessage{}, false, err
		}
	}
	store, err := s.taskStore(rootID)
	if err != nil {
		return ProjectDialogMessage{}, false, err
	}
	if err := ensureProjectDialogSchema(ctx, store.db); err != nil {
		return ProjectDialogMessage{}, false, err
	}
	origin := strings.TrimSpace(in.Origin)
	if origin == projectDeliveryOrigin {
		return ProjectDialogMessage{}, false, ErrProjectDialogResultInvalid
	}
	if origin == "" {
		origin = ProjectDialogOriginUser
	}
	// 单连接任务库须在事务前建表，正文与待答记录随后一起提交。
	if origin == ProjectDialogOriginUser {
		if err := routerReplyLedgerForDB(store.db).ensureSchema(ctx); err != nil {
			return ProjectDialogMessage{}, false, err
		}
	}
	source := strings.TrimSpace(in.Source)
	timeline := strings.TrimSpace(in.Timeline)
	replyToID := strings.TrimSpace(in.ReplyToID)
	clientMessageID := strings.TrimSpace(in.ClientMessageID)
	replyID := strings.TrimSpace(in.ReplyID)
	attachments := normalizeProjectDialogAttachments(in.Attachments)
	workspace := origin == ProjectDialogOriginUser && source == "workspace" && timeline == "project-main" && contextKey == ProjectMainContextKey
	var proof *uploadProof
	if workspace {
		if context.Ref == ref && (strings.TrimSpace(in.OwnerID) == "" || context.OwnerID == ownerID) {
			proof, err = store.newUploadProof(ctx, context, in.Body, clientMessageID, replyID)
			if err != nil {
				return ProjectDialogMessage{}, false, err
			}
		}
		attachments = workspaceUploads(store.root, in.Body)
	}
	if attachments == nil {
		attachments = []ProjectDialogAttachment{}
	}
	attachmentsJSON, err := json.Marshal(attachments)
	if err != nil {
		return ProjectDialogMessage{}, false, fmt.Errorf("project dialog: marshal attachments: %w", err)
	}

	// Generated proposals are part of intake, which may already hold the
	// background write gate. Only actual user input interrupts a writer.
	if origin == ProjectDialogOriginUser && contextKey == ProjectMainContextKey && source != "pilot" {
		gate := store.dialogWriteGate(ref.ProjectID)
		if err := gate.acquire(ctx, nil); err != nil {
			return ProjectDialogMessage{}, false, err
		}
		defer gate.release()
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectDialogMessage{}, false, err
	}
	defer tx.Rollback()
	// 收件与重传共用这一快照，禁止把旧目标的消息登记到新绑定。
	current, ok, err := lookupProjectContext(ctx, tx, rootID, ref.ProjectID, contextKey)
	if err != nil {
		return ProjectDialogMessage{}, false, err
	}
	if !ok || current != context || current.Ref != ref ||
		(strings.TrimSpace(in.OwnerID) != "" && current.OwnerID != ownerID) {
		return ProjectDialogMessage{}, false, ErrProjectInboxTargetMismatch
	}
	existing, err := findExistingProjectDialogMessage(ctx, tx, rootID, ref.ProjectID, contextKey, clientMessageID, replyID)
	if err != nil {
		return ProjectDialogMessage{}, false, err
	}
	if existing != nil {
		// 两个标识若同时出现必须指向同一条原文。客户端只传请求号时，
		// 首次入库由服务生成的 reply_id 无需在重传时提供。
		if existing.ClientMessageID != clientMessageID || (replyID != "" && existing.ReplyID != replyID) ||
			existing.Body != in.Body || existing.Origin != origin || existing.Source != source ||
			existing.Timeline != timeline || existing.ReplyToID != replyToID ||
			(!workspace && !slices.Equal(existing.Attachments, attachments)) {
			return ProjectDialogMessage{}, false, ErrQueuedMessageConflict
		}
		// 旧版可能只保存了正文。重传补齐缺失记录，不重开已答问题，也不补派收据。
		if err := commitProjectDialogMessage(ctx, tx, *existing, projectDialogInboxReceipt{}); err != nil {
			return ProjectDialogMessage{}, false, err
		}
		return *existing, false, nil
	}
	msgID := newID("pmsg")
	if replyID == "" {
		replyID = "dialog:" + msgID
	}
	var seq int64
	if err := tx.QueryRowContext(ctx, `
SELECT COALESCE(MAX(seq), 0) + 1 FROM project_dialog_messages
WHERE root_id = ? AND project_id = ? AND context_key = ?`,
		rootID, ref.ProjectID, contextKey).Scan(&seq); err != nil {
		return ProjectDialogMessage{}, false, fmt.Errorf("project dialog: next seq: %w", err)
	}
	now := time.Now().UTC()
	_, err = tx.ExecContext(ctx, `
INSERT INTO project_dialog_messages (
  id, root_id, project_id, context_key, owner_id, seq, reply_id, reply_to_id,
  client_message_id, body, origin, source, timeline, attachments_json, state, created_at
) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		msgID, rootID, ref.ProjectID, contextKey, context.OwnerID, seq, replyID, replyToID,
		clientMessageID, in.Body, origin, source, timeline, string(attachmentsJSON), "recorded",
		formatProjectTime(now))
	if err != nil {
		return ProjectDialogMessage{}, false, fmt.Errorf("project dialog: insert: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO project_dialog_context_state (
  root_id, project_id, context_key, business_opened, technical_generation, updated_at
) VALUES (?, ?, ?, 0, 0, ?)
ON CONFLICT(root_id, project_id, context_key) DO NOTHING`,
		rootID, ref.ProjectID, contextKey, formatProjectTime(now)); err != nil {
		return ProjectDialogMessage{}, false, fmt.Errorf("project dialog: state: %w", err)
	}
	msg := ProjectDialogMessage{
		ID: msgID, RootID: rootID, ProjectID: ref.ProjectID, ContextKey: contextKey,
		OwnerID: context.OwnerID, Sequence: seq, ReplyID: replyID, ReplyToID: replyToID,
		ClientMessageID: clientMessageID, Body: in.Body, Origin: origin, Source: source,
		Timeline: timeline, Attachments: attachments, State: "recorded", CreatedAt: now,
	}
	if err := saveUploadProof(ctx, tx, current, msgID, msg.Body, proof); err != nil {
		return ProjectDialogMessage{}, false, err
	}
	if err := commitProjectDialogMessage(ctx, tx, msg, projectDialogInboxReceipt{
		inbox:          store.ProjectInbox().WithTx(tx),
		sessionKey:     context.SessionKey,
		bindingVersion: context.Revision,
	}); err != nil {
		return ProjectDialogMessage{}, false, err
	}
	if msg.Origin == ProjectDialogOriginUser {
		s.notifyProjectDialog(msg.RootID, msg.ProjectID, msg.ContextKey)
	}
	return msg, true, nil
}

// commitProjectDialogMessage 在调用方事务内提交原文、待答与（仅新增用户消息）
// 3a received 收据；任何一步失败整体回滚，无半提交。inbox.inbox 为 nil 表示
// 历史重传补齐路径，不写收据。
func commitProjectDialogMessage(ctx context.Context, tx *sql.Tx, msg ProjectDialogMessage, inbox projectDialogInboxReceipt) error {
	if msg.Origin == ProjectDialogOriginUser {
		if err := insertRouterPendingInput(ctx, tx, msg.RootID,
			projectDialogScopeKey(msg.ProjectID, msg.ContextKey), msg.ID, msg.Source, msg.Body); err != nil {
			return fmt.Errorf("project dialog: pending user input: %w", err)
		}
		if inbox.inbox != nil {
			if _, _, err := inbox.receive(ctx, msg); err != nil {
				return fmt.Errorf("project dialog: inbox receipt: %w", err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("project dialog: commit: %w", err)
	}
	return nil
}

func findExistingProjectDialogMessage(ctx context.Context, tx *sql.Tx,
	rootID, projectID, contextKey, clientMessageID, replyID string) (*ProjectDialogMessage, error) {
	query := `SELECT id FROM project_dialog_messages
WHERE root_id = ? AND project_id = ? AND context_key = ? AND (`
	args := []any{rootID, projectID, contextKey}
	clauses := make([]string, 0, 2)
	if clientMessageID != "" {
		clauses = append(clauses, "client_message_id = ?")
		args = append(args, clientMessageID)
	}
	if replyID != "" {
		clauses = append(clauses, "reply_id = ?")
		args = append(args, replyID)
	}
	if len(clauses) == 0 {
		return nil, nil
	}
	query += strings.Join(clauses, " OR ") + `) LIMIT 1`
	var id string
	if err := tx.QueryRowContext(ctx, query, args...).Scan(&id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("project dialog: lookup existing: %w", err)
	}
	msg, err := scanProjectDialogMessage(tx.QueryRowContext(ctx,
		projectDialogSelect+` WHERE id = ?`, id))
	if err != nil {
		return nil, err
	}
	return &msg, nil
}

const projectDialogSelect = `SELECT id, root_id, project_id, context_key, owner_id, seq,
  reply_id, reply_to_id, client_message_id, body, origin, source, timeline,
  attachments_json, state, created_at FROM project_dialog_messages`

func scanProjectDialogMessage(row interface{ Scan(...any) error }) (ProjectDialogMessage, error) {
	var msg ProjectDialogMessage
	var attachmentsJSON, createdAt string
	if err := row.Scan(&msg.ID, &msg.RootID, &msg.ProjectID, &msg.ContextKey, &msg.OwnerID,
		&msg.Sequence, &msg.ReplyID, &msg.ReplyToID, &msg.ClientMessageID, &msg.Body,
		&msg.Origin, &msg.Source, &msg.Timeline, &attachmentsJSON, &msg.State, &createdAt); err != nil {
		return ProjectDialogMessage{}, err
	}
	if strings.TrimSpace(attachmentsJSON) != "" {
		if err := json.Unmarshal([]byte(attachmentsJSON), &msg.Attachments); err != nil {
			return ProjectDialogMessage{}, fmt.Errorf("project dialog: decode attachments: %w", err)
		}
	}
	msg.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdAt)
	return msg, nil
}

func (s *Service) ProjectDialogMessages(ctx context.Context, rootID, projectID, contextKey string) ([]ProjectDialogMessage, error) {
	if s == nil {
		return nil, errors.New("mindfs service not initialized")
	}
	rootID = strings.TrimSpace(rootID)
	projectID = strings.TrimSpace(projectID)
	contextKey = strings.TrimSpace(contextKey)
	if contextKey == "" {
		contextKey = ProjectMainContextKey
	}
	contextKey, err := normalizeProjectContextKey(contextKey)
	if err != nil {
		return nil, err
	}
	store, err := s.taskStore(rootID)
	if err != nil {
		return nil, err
	}
	if err := ensureProjectDialogSchema(ctx, store.db); err != nil {
		return nil, err
	}
	rows, err := store.db.QueryContext(ctx, projectDialogSelect+`
 WHERE root_id = ? AND project_id = ? AND context_key = ? ORDER BY seq ASC`,
		rootID, projectID, contextKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ProjectDialogMessage, 0)
	for rows.Next() {
		msg, err := scanProjectDialogMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, msg)
	}
	return out, rows.Err()
}

func projectDialogBusinessOpened(ctx context.Context, store *TaskStore, rootID, projectID, contextKey string) (bool, int, error) {
	if err := ensureProjectDialogSchema(ctx, store.db); err != nil {
		return false, 0, err
	}
	var opened, generation int
	err := store.db.QueryRowContext(ctx, `
SELECT business_opened, technical_generation FROM project_dialog_context_state
WHERE root_id = ? AND project_id = ? AND context_key = ?`,
		rootID, projectID, contextKey).Scan(&opened, &generation)
	if errors.Is(err, sql.ErrNoRows) {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, err
	}
	return opened != 0, generation, nil
}

func markProjectDialogBusinessOpened(ctx context.Context, store *TaskStore, rootID, projectID, contextKey string) error {
	if err := ensureProjectDialogSchema(ctx, store.db); err != nil {
		return err
	}
	now := formatProjectTime(time.Now().UTC())
	_, err := store.db.ExecContext(ctx, `
INSERT INTO project_dialog_context_state (
  root_id, project_id, context_key, business_opened, technical_generation, updated_at
) VALUES (?, ?, ?, 1, 1, ?)
ON CONFLICT(root_id, project_id, context_key) DO UPDATE SET
  business_opened = 1,
  technical_generation = technical_generation + 1,
  updated_at = excluded.updated_at`,
		rootID, projectID, contextKey, now)
	return err
}
