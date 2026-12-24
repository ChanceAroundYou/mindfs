package kanban

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	configpkg "mindfs/server/internal/config"
)

// ── Store (control-plane file store; versions immutable, drafts CAS) ───────

var (
	ErrDraftConflict = errors.New("draft conflict: base_revision stale")
	// ErrWorkflowRevisionConflict 表示原地保存的 base_revision 已过期。
	ErrWorkflowRevisionConflict = errors.New("workflow revision conflict: base_revision stale")
	// ErrWorkflowNotFound 表示 id 没有对应的 Workflow 定义。
	ErrWorkflowNotFound = errors.New("workflow not found")
	ErrPublishStale     = errors.New("publish rejected: confirmed revision is stale")
	ErrRunConflict      = errors.New("run conflict: revision stale")
	ErrFrozenNodeEdit   = errors.New("cannot edit triggered (frozen) node")
	ErrVersionNotFound  = errors.New("workflow version not found")
	ErrDraftNotFound    = errors.New("workflow draft not found")
	// ErrWorkflowMetaNotFound 表示 id 既没有元数据记录、也不是已存在的 workflow。
	ErrWorkflowMetaNotFound = errors.New("workflow meta not found")
	// ErrDeleteConfirmMismatch 表示删除确认串与 workflow id 不一致。
	ErrDeleteConfirmMismatch = errors.New("delete confirmation does not match workflow id")
	// ErrDeleteForbidden 表示请求节点不是 latest_version 的发布者。
	ErrDeleteForbidden = errors.New("only the publishing node may delete this workflow")
)

// WorkflowMeta 是 workflow 的可读元数据，供自动选择（Task 2 的推荐器）使用。
// 它随控制面 workflows.json 一起持久化，与草稿/版本的正文分离：改元数据不推进
// 草稿 revision、也不产生新版本。
type WorkflowMeta struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Scope 是稳定作用域声明：project 仅所属项目可见，global 处处可见；空按图 root 推导。
	Scope             string   `json:"scope,omitempty"`
	Description       string   `json:"description"`
	UseCases          []string `json:"use_cases"`
	Tags              []string `json:"tags"`
	AutoSelectEnabled bool     `json:"auto_select_enabled"`
	// SourceRunID/SourceNodes trace a reusable workflow back to the successful
	// execution that produced it. They live in the existing control-plane meta
	// record so publishing does not introduce a second version protocol.
	SourceRunID string                      `json:"source_run_id,omitempty"`
	SourceNodes []WorkflowPublishSourceNode `json:"source_nodes,omitempty"`
	// Task 11：保存时提取的参数与成功 Run 的 artifact/权限证据。它们属于普通
	// Workflow 元数据，不新增版本或调度协议。
	Parameters         []WorkflowParameter `json:"parameters,omitempty"`
	SourceArtifactRefs []string            `json:"source_artifact_refs,omitempty"`
	SourcePermissions  []string            `json:"source_permissions,omitempty"`
}

const defaultWorkflowFileName = "workflows.json"

type WorkflowStore struct {
	dir  string // control-plane dir (main node); tests use temp dir
	name string // file name inside dir; empty = workflows.json
	mu   sync.Mutex
	now  func() time.Time
	// failSave 仅测试注入：让 saveLocked 失败，验证迁移的原子回滚。
	failSave func() error
}

// NewWorkflowStore returns a control-plane WorkflowStore. dir is the
// control-plane directory on the main node.
func NewWorkflowStore(dir string) *WorkflowStore {
	return NewWorkflowStoreFile(dir, defaultWorkflowFileName)
}

// NewWorkflowStoreFile opens a store backed by dir/name. The control-plane
// store, the worker-local draft store and the read-only mirror share one
// directory but must never share a file.
func NewWorkflowStoreFile(dir, name string) *WorkflowStore {
	return &WorkflowStore{dir: dir, name: strings.TrimSpace(name), now: time.Now}
}

// NewWorkflowStoreDefault 按配置目录打开控制面 workflow 库
// （工作流属于共享控制面，只有主节点一份）。
func NewWorkflowStoreDefault() (*WorkflowStore, error) {
	dir, err := configpkg.MindFSConfigDir()
	if err != nil {
		return nil, err
	}
	return NewWorkflowStore(dir), nil
}

// NewWorkflowStoreAt is an alias for tests / explicit dir injection.
func NewWorkflowStoreAt(dir string) *WorkflowStore {
	return NewWorkflowStore(dir)
}

// Path is the file this store reads and writes. Exported so tests and
// callers can prove the three stores never share a file.
func (s *WorkflowStore) Path() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pathLocked()
}

func (s *WorkflowStore) pathLocked() string {
	if s.dir == "" {
		s.dir = filepath.Join(os.TempDir(), "mindfs-workflows")
	}
	name := s.name
	if name == "" {
		name = defaultWorkflowFileName
	}
	return filepath.Join(s.dir, name)
}

func (s *WorkflowStore) nowT() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

type workflowFile struct {
	// SchemaVersion 是迁移 marker：0=遗留格式，1=Workflow/Runflow 契约。
	// 迁移只新增不删除：遗留 Drafts/Versions/Proposals/Deleted 原样保留作档案。
	SchemaVersion int `json:"schema_version,omitempty"`
	// Workflows 是静态 Workflow 定义表（Runflow 改造）：迁移从 Drafts/Versions
	// 折叠而来；新契约只读写这里。
	Workflows map[string]*Workflow                `json:"workflows,omitempty"`
	Drafts    map[string]*WorkflowDraft           `json:"drafts"`
	Versions  map[string]*WorkflowVersion         `json:"versions"`
	Proposals map[string]*WorkflowPublishProposal `json:"publish_proposals,omitempty"`
	Meta      map[string]*WorkflowMeta            `json:"meta,omitempty"`
	NextSeq   map[string]int                      `json:"next_seq"`
	// Deleted 是墓碑表：删除只写这里，不删 NextSeq，避免版本号复用。
	Deleted map[string]*WorkflowTombstone `json:"deleted,omitempty"`
}

func (s *WorkflowStore) loadLocked() (*workflowFile, error) {
	b, err := os.ReadFile(s.pathLocked())
	if err != nil {
		if os.IsNotExist(err) {
			// 全新 store 生来就是规范 schema：没有遗留数据可迁移，marker 随首次写入落盘。
			return &workflowFile{SchemaVersion: canonicalWorkflowSchemaVersion, Workflows: map[string]*Workflow{}, Drafts: map[string]*WorkflowDraft{}, Versions: map[string]*WorkflowVersion{}, Proposals: map[string]*WorkflowPublishProposal{}, Meta: map[string]*WorkflowMeta{}, NextSeq: map[string]int{}, Deleted: map[string]*WorkflowTombstone{}}, nil
		}
		return nil, err
	}
	var f workflowFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, err
	}
	if f.Workflows == nil {
		f.Workflows = map[string]*Workflow{}
	}
	if f.Drafts == nil {
		f.Drafts = map[string]*WorkflowDraft{}
	}
	if f.SchemaVersion != canonicalWorkflowSchemaVersion {
		if err := s.migrateIfNeededLocked(&f); err != nil {
			return nil, err
		}
	}
	if f.Versions == nil {
		f.Versions = map[string]*WorkflowVersion{}
	}
	if f.Proposals == nil {
		f.Proposals = map[string]*WorkflowPublishProposal{}
	}
	if f.Meta == nil {
		f.Meta = map[string]*WorkflowMeta{}
	}
	if f.NextSeq == nil {
		f.NextSeq = map[string]int{}
	}
	if f.Deleted == nil {
		f.Deleted = map[string]*WorkflowTombstone{}
	}
	return &f, nil
}

func (s *WorkflowStore) saveLocked(f *workflowFile) error {
	if s.failSave != nil {
		if err := s.failSave(); err != nil {
			return err
		}
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.pathLocked()), 0o755); err != nil {
		return err
	}
	tmp := s.pathLocked() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.pathLocked())
}

func newRunID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return "run-" + hex.EncodeToString(b)
}

func newWorkflowID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return "wf-" + hex.EncodeToString(b)
}

// ── Workflow 静态定义契约（Runflow 改造 2026-12-17）─────────────────────────
//
// SaveWorkflow 是唯一写入口：id 为空 = 新建（新 ID、r1、不继承任何来源关系，
// 「另存为」也走这里——没有覆盖、没有继承）；id 非空 = 原地保存，baseRevision
// 必须等于当前 revision（CAS），过期返回 ErrWorkflowRevisionConflict。
// revision 是 CAS 令牌，不是用户可见的版本链。

// SaveWorkflow saves (creates or updates in place) a static Workflow definition.
func (s *WorkflowStore) SaveWorkflow(ctx context.Context, id, baseRevision, name, author string, graph WorkflowDefinition) (Workflow, error) {
	if err := ValidateWorkflowDefinitionForAuthoring(graph); err != nil {
		return Workflow{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return Workflow{}, errors.New("workflow name required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return Workflow{}, err
	}
	now := s.nowT()
	if id == "" {
		w := &Workflow{ID: newWorkflowID(), Name: name, Revision: "r1", Graph: cloneGraph(graph), Author: author, UpdatedAt: now}
		f.Workflows[w.ID] = w
		if f.NextSeq[w.ID] < 1 {
			f.NextSeq[w.ID] = 1
		}
		if err := s.saveLocked(f); err != nil {
			return Workflow{}, err
		}
		return *w, nil
	}
	w, ok := f.Workflows[id]
	if !ok {
		return Workflow{}, ErrWorkflowNotFound
	}
	if w.Revision != baseRevision {
		return *w, ErrWorkflowRevisionConflict
	}
	seq := f.NextSeq[id] + 1
	w.Name = name
	w.Revision = fmt.Sprintf("r%d", seq)
	w.Graph = cloneGraph(graph)
	w.Author = author
	w.UpdatedAt = now
	f.NextSeq[id] = seq
	if err := s.saveLocked(f); err != nil {
		return Workflow{}, err
	}
	return *w, nil
}

// GetWorkflow returns the static Workflow definition by id.
func (s *WorkflowStore) GetWorkflow(ctx context.Context, id string) (Workflow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return Workflow{}, err
	}
	w, ok := f.Workflows[id]
	if !ok {
		return Workflow{}, ErrWorkflowNotFound
	}
	return *w, nil
}

// CreateDraft creates a draft at revision r1 (or fails if draft exists).
func (s *WorkflowStore) CreateDraft(ctx context.Context, workflowID, rootID, author string, graph WorkflowDefinition) (WorkflowDraft, error) {
	if workflowID = strings.TrimSpace(workflowID); workflowID == "" {
		return WorkflowDraft{}, errors.New("workflow id required")
	}
	if err := ValidateWorkflowDefinitionForAuthoring(graph); err != nil {
		return WorkflowDraft{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return WorkflowDraft{}, err
	}
	if _, ok := f.Drafts[workflowID]; ok {
		return WorkflowDraft{}, errors.New("draft already exists")
	}
	graph.RootID = rootID
	d := &WorkflowDraft{WorkflowID: workflowID, Revision: "r1", Graph: graph, Author: author, UpdatedAt: s.nowT()}
	f.Drafts[workflowID] = d
	// NextSeq 只前进：墓碑删除后重建同 id 草稿时，版本号不得回退复用。
	if f.NextSeq[workflowID] < 1 {
		f.NextSeq[workflowID] = 1
	}
	if err := s.saveLocked(f); err != nil {
		return WorkflowDraft{}, err
	}
	return *d, nil
}

// UpdateDraft applies CAS: baseRevision must equal current revision.
func (s *WorkflowStore) UpdateDraft(ctx context.Context, workflowID, baseRevision, author string, graph WorkflowDefinition) (WorkflowDraft, error) {
	if err := ValidateWorkflowDefinitionForAuthoring(graph); err != nil {
		return WorkflowDraft{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return WorkflowDraft{}, err
	}
	d, ok := f.Drafts[workflowID]
	if !ok {
		return WorkflowDraft{}, ErrDraftNotFound
	}
	if d.Revision != baseRevision {
		return *d, ErrDraftConflict
	}
	seq := f.NextSeq[workflowID] + 1
	d.Revision = fmt.Sprintf("r%d", seq)
	d.Graph = graph
	d.Parameters = filterWorkflowParametersReferencedByGraph(d.Parameters, graph)
	d.Author = author
	d.UpdatedAt = s.nowT()
	f.NextSeq[workflowID] = seq
	if err := s.saveLocked(f); err != nil {
		return WorkflowDraft{}, err
	}
	return *d, nil
}

// PublishDraft publishes only if confirmedRevision == current draft revision.
// Old confirmations cannot publish new content (they fail with ErrPublishStale).
func (s *WorkflowStore) PublishDraft(ctx context.Context, workflowID, confirmedRevision, publishedBy string) (WorkflowVersion, error) {
	return s.PublishDraftWithParameters(ctx, workflowID, confirmedRevision, publishedBy, nil)
}

// PublishDraftWithParameters 与 PublishDraft 相同，但把 Task 11 提取的参数
// 冻结到版本上。params == nil 表示沿用草稿已有的参数；非 nil 时以请求为准。
func (s *WorkflowStore) PublishDraftWithParameters(ctx context.Context, workflowID, confirmedRevision, publishedBy string, params []WorkflowParameter) (WorkflowVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return WorkflowVersion{}, err
	}
	if params != nil {
		d, ok := f.Drafts[workflowID]
		if !ok {
			return WorkflowVersion{}, ErrDraftNotFound
		}
		d.Parameters = append([]WorkflowParameter(nil), params...)
	}
	v, err := s.publishDraftLocked(f, workflowID, confirmedRevision, publishedBy)
	if err != nil {
		return WorkflowVersion{}, err
	}
	if err := s.saveLocked(f); err != nil {
		return WorkflowVersion{}, err
	}
	return v, nil
}

// publishDraftLocked creates the immutable version in f without saving. Callers
// hold s.mu and must persist f; proposal confirmation uses this so the version
// and the proposal status change commit in one write.
func (s *WorkflowStore) publishDraftLocked(f *workflowFile, workflowID, confirmedRevision, publishedBy string) (WorkflowVersion, error) {
	d, ok := f.Drafts[workflowID]
	if !ok {
		return WorkflowVersion{}, ErrDraftNotFound
	}
	if d.Revision != confirmedRevision {
		return WorkflowVersion{}, ErrPublishStale
	}
	seq := f.NextSeq[workflowID]
	verID := fmt.Sprintf("%s:v%d", workflowID, seq)
	// Versions are immutable. Re-publishing the same revision is idempotent;
	// a version id collision with different content fails closed instead of
	// silently replacing the published record.
	if existing, ok := f.Versions[verID]; ok {
		if existing.Revision != confirmedRevision {
			return WorkflowVersion{}, fmt.Errorf("workflow version %s already exists for revision %s, refusing to overwrite with %s", verID, existing.Revision, confirmedRevision)
		}
		return *existing, nil
	}
	// deep copy graph so later draft edits cannot mutate the published version
	graphCopy := cloneGraph(d.Graph)
	params := filterWorkflowParametersReferencedByGraph(d.Parameters, graphCopy)
	// 发布是 {param.*} 的冻结点：引用没有值或占位符畸形时拒绝写出版本，
	// 否则新 Run 会把这些字面量直接交给 Agent。
	if err := validateWorkflowParameterBindings(graphCopy, params, "publish workflow "+workflowID); err != nil {
		return WorkflowVersion{}, err
	}
	v := &WorkflowVersion{Version: verID, WorkflowID: workflowID, Revision: d.Revision, Graph: graphCopy, Parameters: params, Author: d.Author, PublishedBy: publishedBy, PublishedAt: s.nowT()}
	f.Versions[verID] = v
	if meta, ok := f.Meta[workflowID]; ok {
		meta.Parameters = append([]WorkflowParameter(nil), params...)
	}
	return *v, nil
}

func cloneGraph(g WorkflowDefinition) WorkflowDefinition {
	b, _ := json.Marshal(g)
	var out WorkflowDefinition
	json.Unmarshal(b, &out)
	return out
}

func (s *WorkflowStore) GetVersion(ctx context.Context, version string) (WorkflowVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return WorkflowVersion{}, err
	}
	v, ok := f.Versions[version]
	if !ok {
		return WorkflowVersion{}, ErrVersionNotFound
	}
	return *v, nil
}

// EditRunGraph on the control-plane store is intentionally unsupported. Runtime graph
// snapshots are data-plane records and must be edited through the task's TaskStore.
func (s *WorkflowStore) EditRunGraph(ctx context.Context, runID string, baseRevision int, graph WorkflowDefinition) error {
	return errors.New("workflow runs are task-node data-plane records; use TaskStore.EditRunflowGraph")
}

// hasCatalog reports whether the store holds any draft or version. Used by
// execution to distinguish "this node has no workflow library at all" from
// "the requested version is missing".
func (s *WorkflowStore) hasCatalog() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return false
	}
	return len(f.Workflows) > 0 || len(f.Drafts) > 0 || len(f.Versions) > 0
}

// ListDrafts returns all drafts sorted by workflow id.
func (s *WorkflowStore) ListDrafts(ctx context.Context) ([]WorkflowDraft, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	out := make([]WorkflowDraft, 0, len(f.Drafts))
	for _, d := range f.Drafts {
		out = append(out, *d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].WorkflowID < out[j].WorkflowID })
	return out, nil
}

// ListVersions returns all published workflow versions sorted by version id.
func (s *WorkflowStore) ListVersions(ctx context.Context) ([]WorkflowVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	out := make([]WorkflowVersion, 0, len(f.Versions))
	for _, v := range f.Versions {
		out = append(out, *v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	return out, nil
}
