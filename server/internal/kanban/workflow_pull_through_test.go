package kanban

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type fakeWorkflowRemote struct {
	mu      sync.Mutex
	catalog WorkflowRemoteCatalog
	err     error
	calls   int
}

func (f *fakeWorkflowRemote) PullWorkflowCatalog(ctx context.Context) (WorkflowRemoteCatalog, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return WorkflowRemoteCatalog{}, f.err
	}
	return f.catalog, nil
}

func (f *fakeWorkflowRemote) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func remoteCatalog() WorkflowRemoteCatalog {
	return WorkflowRemoteCatalog{
		Metas: []WorkflowMeta{{
			ID:                "wf-remote",
			Name:              "远端流程",
			AutoSelectEnabled: true,
		}},
		Versions: []WorkflowVersion{{
			Version:    "wf-remote:v1",
			WorkflowID: "wf-remote",
			Revision:   "r1",
			Graph:      wfDef(wfNode("a", NodeKindAgent)),
			Author:     "node:wsl-1",
		}},
	}
}

func newPullThroughActivity(t *testing.T) (*ActivityService, *fakeWorkflowRemote, *WorkflowStore, *WorkflowStore) {
	t.Helper()
	dir := t.TempDir()
	control := newWorkflowStore(t.TempDir())
	local := NewWorkflowStoreFile(dir, "workflows.local.json")
	mirror := NewWorkflowStoreFile(dir, "workflows.mirror.json")
	// 生产装配（ActivityServiceForRoot）会带上推荐器；空的候选库要靠它区分
	// 「库空→ErrNoAvailableWorkflows」与「有库但无法推荐→ErrNoRecommendation」。
	// 推荐器读镜像库，拉取落盘后即可看到远端 available。
	recommender := NewWorkflowRecommender(mirror, fakeWorkflowLLM{response: `{"workflow_id":"wf-remote","reason":"远端","match_score":0.9}`})
	svc := NewActivityService(nil, control, recommender)
	svc.SetWorkflowSources(local, mirror)
	src := &fakeWorkflowRemote{catalog: remoteCatalog()}
	svc.SetWorkflowRemote(NewWorkflowRemotePuller(src, mirror, nil, time.Minute))
	return svc, src, control, mirror
}

func TestWorkflowRemotePullerWritesMirrorAndCachesForTTL(t *testing.T) {
	mirror := NewWorkflowStoreFile(t.TempDir(), "workflows.mirror.json")
	src := &fakeWorkflowRemote{catalog: remoteCatalog()}
	puller := NewWorkflowRemotePuller(src, mirror, nil, time.Minute)
	now := time.Unix(1000, 0)
	puller.now = func() time.Time { return now }

	if err := puller.EnsureCatalog(context.Background(), false); err != nil {
		t.Fatalf("EnsureCatalog: %v", err)
	}
	if _, err := mirror.GetVersion(context.Background(), "wf-remote:v1"); err != nil {
		t.Fatalf("mirror missing pulled version: %v", err)
	}
	if meta, err := mirror.GetMeta(context.Background(), "wf-remote"); err != nil || meta.Name != "远端流程" {
		t.Fatalf("mirror meta = %+v, %v", meta, err)
	}
	now = now.Add(30 * time.Second)
	if err := puller.EnsureCatalog(context.Background(), false); err != nil {
		t.Fatalf("EnsureCatalog within TTL: %v", err)
	}
	if got := src.callCount(); got != 1 {
		t.Fatalf("remote calls within TTL = %d, want 1", got)
	}
	now = now.Add(31 * time.Second)
	if err := puller.EnsureCatalog(context.Background(), false); err != nil {
		t.Fatalf("EnsureCatalog after TTL: %v", err)
	}
	if got := src.callCount(); got != 2 {
		t.Fatalf("remote calls after TTL = %d, want 2", got)
	}
}

func TestWorkflowRemotePullerSurfacesErrorAndCachesIt(t *testing.T) {
	mirror := NewWorkflowStoreFile(t.TempDir(), "workflows.mirror.json")
	src := &fakeWorkflowRemote{err: errors.New("controller down")}
	puller := NewWorkflowRemotePuller(src, mirror, nil, time.Minute)
	now := time.Unix(1000, 0)
	puller.now = func() time.Time { return now }

	if err := puller.EnsureCatalog(context.Background(), false); err == nil {
		t.Fatal("EnsureCatalog: want error")
	}
	if err := puller.EnsureCatalog(context.Background(), false); err == nil {
		t.Fatal("EnsureCatalog within TTL: want cached error")
	}
	if got := src.callCount(); got != 1 {
		t.Fatalf("remote calls within TTL = %d, want 1", got)
	}
	if err := puller.EnsureCatalog(context.Background(), true); err == nil {
		t.Fatal("EnsureCatalog force: want error")
	}
	if got := src.callCount(); got != 2 {
		t.Fatalf("remote calls after force = %d, want 2", got)
	}
}

func TestResolveSpecifiedVersionPullsThroughRemote(t *testing.T) {
	svc, src, _, mirror := newPullThroughActivity(t)
	id := "wf-remote"
	v, err := svc.resolveWorkflowVersion(context.Background(), "跑远端流程", CommentWorkflowChoiceSpecified, &id)
	if err != nil {
		t.Fatalf("resolve specified: %v", err)
	}
	if v.Version != "wf-remote:v1" {
		t.Fatalf("resolved version = %q, want wf-remote:v1", v.Version)
	}
	if got := src.callCount(); got != 1 {
		t.Fatalf("remote calls = %d, want 1", got)
	}
	if _, err := mirror.GetVersion(context.Background(), "wf-remote:v1"); err != nil {
		t.Fatalf("mirror not written: %v", err)
	}
	// 第二次解析在 TTL 内，不应再次拉取。
	again, err := svc.resolveWorkflowVersion(context.Background(), "再跑一次", CommentWorkflowChoiceSpecified, &id)
	if err != nil || again.Version != "wf-remote:v1" {
		t.Fatalf("second resolve = %+v, %v", again, err)
	}
	if got := src.callCount(); got != 1 {
		t.Fatalf("remote calls after second resolve = %d, want 1", got)
	}
}

func TestResolveEmptyChoiceUsesRemoteAvailable(t *testing.T) {
	svc, src, _, _ := newPullThroughActivity(t)
	v, err := svc.resolveWorkflowVersion(context.Background(), "随便", CommentWorkflowChoiceEmpty, nil)
	if err != nil {
		t.Fatalf("resolve empty: %v", err)
	}
	if v.Version != "wf-remote:v1" {
		t.Fatalf("auto-selected version = %q, want wf-remote:v1", v.Version)
	}
	if got := src.callCount(); got != 1 {
		t.Fatalf("remote calls = %d, want 1", got)
	}
}

func TestResolveSpecifiedVersionFailsVisiblyWhenRemoteDown(t *testing.T) {
	svc, src, _, _ := newPullThroughActivity(t)
	src.err = errors.New("controller down")
	id := "wf-remote"
	_, err := svc.resolveWorkflowVersion(context.Background(), "跑远端流程", CommentWorkflowChoiceSpecified, &id)
	if !errors.Is(err, ErrVersionNotFound) {
		t.Fatalf("resolve specified err = %v, want ErrVersionNotFound", err)
	}
	if got := src.callCount(); got != 1 {
		t.Fatalf("remote calls = %d, want 1", got)
	}
}

func TestEnsureWorkflowCatalogPullsWhenLocalIsEmpty(t *testing.T) {
	svc, src, _, _ := newPullThroughActivity(t)
	if !svc.ensureWorkflowCatalog(context.Background()) {
		t.Fatal("ensureWorkflowCatalog = false after successful pull")
	}
	if got := src.callCount(); got != 1 {
		t.Fatalf("remote calls = %d, want 1", got)
	}
	src.err = errors.New("controller down")
	mirror := NewWorkflowStoreFile(t.TempDir(), "workflows.mirror.json")
	svc.SetWorkflowSources(NewWorkflowStoreFile(t.TempDir(), "workflows.local.json"), mirror)
	svc.SetWorkflowRemote(NewWorkflowRemotePuller(src, mirror, nil, time.Minute))
	if svc.ensureWorkflowCatalog(context.Background()) {
		t.Fatal("ensureWorkflowCatalog = true although remote failed and local is empty")
	}
}
