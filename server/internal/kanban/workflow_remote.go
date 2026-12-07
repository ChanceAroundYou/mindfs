package kanban

import (
	"context"
	"errors"
	"fmt"
	"strings"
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
// 主控的作者工作区，worker 只需要元数据、不可变版本与墓碑。
// 墓碑必须随目录下发：否则 worker 的镜像与存量缓存会一直保留已删除的工作流。
type WorkflowRemoteCatalog struct {
	Metas    []WorkflowMeta
	Versions []WorkflowVersion
	Deleted  []WorkflowTombstone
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
//
// legacy 是 P3 之前 worker 上的 workflows.json 缓存（可能是手工拷贝的存量），
// 与镜像一起接收墓碑删除，否则 specified 仍能解析到已删除的工作流。
type WorkflowRemotePuller struct {
	source  WorkflowRemoteSource
	mirror  *WorkflowStore
	legacy  *WorkflowStore
	ttl     time.Duration
	timeout time.Duration
	now     func() time.Time

	mu       sync.Mutex
	pulled   bool
	lastPull time.Time
	lastErr  error
}

func NewWorkflowRemotePuller(source WorkflowRemoteSource, mirror, legacy *WorkflowStore, ttl time.Duration) *WorkflowRemotePuller {
	if ttl <= 0 {
		ttl = DefaultWorkflowCatalogTTL
	}
	return &WorkflowRemotePuller{
		source:  source,
		mirror:  mirror,
		legacy:  legacy,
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

// apply 先把墓碑清掉再落 metas/versions：同一轮里「删除后重新发布」时，
// 墓碑后的新版本要能留下。镜像与 legacy 缓存都清，但每个库各自用本库最高
// 版本判断是否比墓碑新——更新的副本不因旧墓碑被误删。
func (p *WorkflowRemotePuller) apply(catalog WorkflowRemoteCatalog) error {
	stores := make([]*WorkflowStore, 0, 2)
	if p.mirror != nil {
		stores = append(stores, p.mirror)
	}
	if p.legacy != nil && p.legacy != p.mirror {
		stores = append(stores, p.legacy)
	}
	for _, tomb := range catalog.Deleted {
		id := strings.TrimSpace(tomb.ID)
		if id == "" {
			continue
		}
		for _, store := range stores {
			newer, err := storeHasVersionNewerThan(store, id, tomb.LatestVersion)
			if err != nil {
				return fmt.Errorf("prune workflow %s: %w", id, err)
			}
			if newer {
				continue
			}
			if err := store.RemoveForSync(id); err != nil {
				return fmt.Errorf("remove workflow %s: %w", id, err)
			}
		}
	}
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

// storeHasVersionNewerThan 报告 store 里该工作流是否存在版本号高于墓碑记录的
// latestVersion 的版本；latestVersion 为空按「没有存活版本」处理。
func storeHasVersionNewerThan(store *WorkflowStore, id, latestVersion string) (bool, error) {
	tombSeq, err := WorkflowVersionSeq(id, strings.TrimSpace(latestVersion))
	if err != nil {
		return false, nil
	}
	versions, err := store.ListVersions(context.Background())
	if err != nil {
		return false, err
	}
	for _, v := range versions {
		if v.WorkflowID != id {
			continue
		}
		seq, err := WorkflowVersionSeq(id, v.Version)
		if err == nil && seq > tombSeq {
			return true, nil
		}
	}
	return false, nil
}

// EnsureWorkflowCatalog 是 HTTP/装配层触发目录拉取的入口。controller/edge 与
// 未配置 relay 的 worker 返回 ErrWorkflowRemoteUnavailable，调用方保持本地行为。
func (s *Service) EnsureWorkflowCatalog(ctx context.Context, force bool) error {
	if s == nil || s.WorkflowRemote == nil {
		return ErrWorkflowRemoteUnavailable
	}
	return s.WorkflowRemote.EnsureCatalog(ctx, force)
}
