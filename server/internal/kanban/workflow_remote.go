package kanban

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// DefaultWorkflowCatalogTTL 是 worker 两次拉取主控目录的最小间隔。
const DefaultWorkflowCatalogTTL = 60 * time.Second

// DefaultWorkflowRemoteTimeout 是单次目录拉取的超时；拉取发生在请求路径上，
// 不能让主控不可达拖住整个回合。
const DefaultWorkflowRemoteTimeout = 10 * time.Second

// ErrWorkflowRemoteUnavailable 表示这台机器没有可用的主控目录来源
// （controller/edge，或 worker 未配置 relay）。
var ErrWorkflowRemoteUnavailable = errors.New("workflow remote source unavailable")

// WorkflowRemoteCatalog 是主控发布库的只读目录。草稿不参与拉取：它们是
// 主控的作者工作区，worker 只需要元数据与不可变版本。
type WorkflowRemoteCatalog struct {
	Metas    []WorkflowMeta
	Versions []WorkflowVersion
}

// WorkflowRemoteSource 是 worker 拉取主控目录的端口。
// controlsync.WorkflowRelayClient 是生产实现。
type WorkflowRemoteSource interface {
	PullWorkflowCatalog(ctx context.Context) (WorkflowRemoteCatalog, error)
}

// WorkflowCatalogPuller 是解析路径使用的拉取端口；测试可注入假实现。
type WorkflowCatalogPuller interface {
	EnsureCatalog(ctx context.Context, force bool) error
}

// WorkflowRemotePuller 给远端目录加 TTL 缓存，并把成功结果写入只读镜像。
// 失败也记录时间：主控不可达时 60 秒内不重复重试，避免每个回合都等超时。
type WorkflowRemotePuller struct {
	source  WorkflowRemoteSource
	mirror  *WorkflowStore
	ttl     time.Duration
	timeout time.Duration
	now     func() time.Time

	mu       sync.Mutex
	pulled   bool
	lastPull time.Time
	lastErr  error
}

func NewWorkflowRemotePuller(source WorkflowRemoteSource, mirror *WorkflowStore, ttl time.Duration) *WorkflowRemotePuller {
	if ttl <= 0 {
		ttl = DefaultWorkflowCatalogTTL
	}
	return &WorkflowRemotePuller{
		source:  source,
		mirror:  mirror,
		ttl:     ttl,
		timeout: DefaultWorkflowRemoteTimeout,
		now:     time.Now,
	}
}

// EnsureCatalog 在 TTL 过期后拉取一次目录。force=true 跳过缓存（发布后刷新）。
// 成功时 metas/versions 写入镜像；失败返回原始错误，调用方决定降级语义。
func (p *WorkflowRemotePuller) EnsureCatalog(ctx context.Context, force bool) error {
	if p == nil || p.source == nil || p.mirror == nil {
		return ErrWorkflowRemoteUnavailable
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	if !force && p.pulled && now.Sub(p.lastPull) < p.ttl {
		return p.lastErr
	}
	p.pulled = true
	p.lastPull = now
	catalog, err := p.fetch(ctx)
	if err != nil {
		p.lastErr = err
		return err
	}
	if err := p.apply(catalog); err != nil {
		p.lastErr = err
		return err
	}
	p.lastErr = nil
	return nil
}

func (p *WorkflowRemotePuller) fetch(ctx context.Context) (WorkflowRemoteCatalog, error) {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	catalog, err := p.source.PullWorkflowCatalog(ctx)
	if err != nil {
		return WorkflowRemoteCatalog{}, fmt.Errorf("pull workflow catalog: %w", err)
	}
	return catalog, nil
}

func (p *WorkflowRemotePuller) apply(catalog WorkflowRemoteCatalog) error {
	for _, meta := range catalog.Metas {
		if meta.ID == "" {
			continue
		}
		if err := p.mirror.ApplyMetaForSync(meta); err != nil {
			return fmt.Errorf("apply workflow meta %s: %w", meta.ID, err)
		}
	}
	for _, version := range catalog.Versions {
		if version.Version == "" {
			continue
		}
		if err := p.mirror.ApplyVersionForSync(version); err != nil {
			return fmt.Errorf("apply workflow version %s: %w", version.Version, err)
		}
	}
	return nil
}

// EnsureWorkflowCatalog 是 HTTP/装配层触发目录拉取的入口。controller/edge 与
// 未配置 relay 的 worker 返回 ErrWorkflowRemoteUnavailable，调用方保持本地行为。
func (s *Service) EnsureWorkflowCatalog(ctx context.Context, force bool) error {
	if s == nil || s.WorkflowRemote == nil {
		return ErrWorkflowRemoteUnavailable
	}
	return s.WorkflowRemote.EnsureCatalog(ctx, force)
}
