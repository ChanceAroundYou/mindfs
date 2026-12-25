package kanban

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Project Router 2c：Router 的固定只读边界。
//
// 只读不是「给 Router 一个 shell 再提醒它别写」。授权对象（任务归属的项目与工作区根）
// 和适配器能力验证结果必须同时有效，才开放固定只读工具；任一缺失默认关闭。
// 工具只接受相对授权根的文件、日志、Git 差异和资源查询，不接受任意命令、写入参数
// 或通用会话转发。跨项目、越根、符号链接、敏感路径与超限请求一律拒绝。

var (
	ErrRouterReadDisabled             = errors.New("router read boundary disabled")
	ErrRouterReadUnauthorized         = errors.New("router read boundary unauthorized")
	ErrRouterReadCapabilityUnverified = errors.New("router read adapter capability unverified")
	ErrRouterReadOutOfRoot            = errors.New("router read path outside authorized root")
	ErrRouterReadSymlink              = errors.New("router read symlink denied")
	ErrRouterReadSensitive            = errors.New("router read sensitive path denied")
	ErrRouterReadCrossProject         = errors.New("router read cross-project reference denied")
	ErrRouterReadTooLarge             = errors.New("router read request exceeds size limit")
	ErrRouterReadBinary               = errors.New("router read binary or non-UTF-8 content denied")
)

// RouterReadCapability 是某个 Router 适配器逐项验证后的只读能力声明。
// 四个执行边界都必须为真才允许开放：工具策略强制执行、工作目录隔离、内置工具
// 关闭、外接工具关闭；Adapter 为空或未验证的配置默认不开放。
type RouterReadCapability struct {
	Adapter                  string
	Verified                 bool
	VerifiedAt               time.Time
	ToolPolicyEnforced       bool
	WorkingDirectoryIsolated bool
	BuiltinToolsDisabled     bool
	ExternalToolsDisabled    bool
}

func (c RouterReadCapability) validated() error {
	if strings.TrimSpace(c.Adapter) == "" || !c.Verified || c.VerifiedAt.IsZero() ||
		!c.ToolPolicyEnforced || !c.WorkingDirectoryIsolated ||
		!c.BuiltinToolsDisabled || !c.ExternalToolsDisabled {
		return ErrRouterReadCapabilityUnverified
	}
	return nil
}

// RouterReadAuthorization 是一次 Router 回合的只读授权对象。RootPath 是已解析的
// 项目工作区根；任务 id 给了就必须和当前任务一致。ExpiresAt 为零表示不作期限。
type RouterReadAuthorization struct {
	Authorized bool
	ActorID    string
	ProjectID  string
	RootID     string
	RootPath   string
	TaskID     string
	ExpiresAt  time.Time
}

// RouterReadBoundary 把授权与能力验证绑到工具环境上。nil 接收者表示未配置边界，
// 所有新只读工具默认关闭。Now 只供测试注入时钟，生产用 time.Now。
type RouterReadBoundary struct {
	Authorization RouterReadAuthorization
	Capability    RouterReadCapability
	Now           func() time.Time
}

type routerReadTarget struct {
	auth    RouterReadAuthorization
	root    string
	adapter string
}

func (b *RouterReadBoundary) authorize(brief *SituationBrief) (*routerReadTarget, error) {
	if b == nil {
		return nil, ErrRouterReadDisabled
	}
	if err := b.Capability.validated(); err != nil {
		return nil, err
	}
	auth := b.Authorization
	if !auth.Authorized || strings.TrimSpace(auth.ActorID) == "" ||
		strings.TrimSpace(auth.ProjectID) == "" || strings.TrimSpace(auth.RootID) == "" ||
		strings.TrimSpace(auth.RootPath) == "" {
		return nil, ErrRouterReadUnauthorized
	}
	now := time.Now().UTC()
	if b.Now != nil {
		now = b.Now().UTC()
	}
	if !auth.ExpiresAt.IsZero() && !now.Before(auth.ExpiresAt) {
		return nil, ErrRouterReadUnauthorized
	}
	if brief == nil || strings.TrimSpace(brief.Task.ID) == "" {
		return nil, errors.New("router read boundary: no task for this turn")
	}
	if brief.Task.RootID == "" || brief.Task.RootID != auth.RootID {
		return nil, ErrRouterReadCrossProject
	}
	if auth.TaskID != "" && auth.TaskID != brief.Task.ID {
		return nil, ErrRouterReadCrossProject
	}
	rootPath := filepath.Clean(strings.TrimSpace(auth.RootPath))
	if !filepath.IsAbs(rootPath) || rootPath == string(filepath.Separator) {
		return nil, ErrRouterReadOutOfRoot
	}
	info, err := os.Lstat(rootPath)
	if err != nil {
		return nil, fmt.Errorf("router read root unavailable: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, ErrRouterReadSymlink
	}
	if !info.IsDir() {
		return nil, errors.New("router read root is not a directory")
	}
	resolvedRoot, err := filepath.EvalSymlinks(rootPath)
	if err != nil {
		return nil, fmt.Errorf("resolve router read root: %w", err)
	}
	resolvedRoot = filepath.Clean(resolvedRoot)
	if resolvedRoot == string(filepath.Separator) {
		return nil, ErrRouterReadOutOfRoot
	}
	return &routerReadTarget{auth: auth, root: resolvedRoot, adapter: strings.TrimSpace(b.Capability.Adapter)}, nil
}

// authorizeProjectRoot 校验授权根本身（不要求 Task 上下文），供项目主对话只读回合使用。
func (b *RouterReadBoundary) authorizeProjectRoot() (*routerReadTarget, error) {
	if b == nil {
		return nil, ErrRouterReadDisabled
	}
	if err := b.Capability.validated(); err != nil {
		return nil, err
	}
	auth := b.Authorization
	if !auth.Authorized || strings.TrimSpace(auth.ActorID) == "" ||
		strings.TrimSpace(auth.ProjectID) == "" || strings.TrimSpace(auth.RootID) == "" ||
		strings.TrimSpace(auth.RootPath) == "" {
		return nil, ErrRouterReadUnauthorized
	}
	now := time.Now().UTC()
	if b.Now != nil {
		now = b.Now().UTC()
	}
	if !auth.ExpiresAt.IsZero() && !now.Before(auth.ExpiresAt) {
		return nil, ErrRouterReadUnauthorized
	}
	rootPath := filepath.Clean(strings.TrimSpace(auth.RootPath))
	if !filepath.IsAbs(rootPath) || rootPath == string(filepath.Separator) {
		return nil, ErrRouterReadOutOfRoot
	}
	info, err := os.Lstat(rootPath)
	if err != nil {
		return nil, fmt.Errorf("router read root unavailable: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, ErrRouterReadSymlink
	}
	if !info.IsDir() {
		return nil, errors.New("router read root is not a directory")
	}
	resolvedRoot, err := filepath.EvalSymlinks(rootPath)
	if err != nil {
		return nil, fmt.Errorf("resolve router read root: %w", err)
	}
	resolvedRoot = filepath.Clean(resolvedRoot)
	if resolvedRoot == string(filepath.Separator) {
		return nil, ErrRouterReadOutOfRoot
	}
	return &routerReadTarget{auth: auth, root: resolvedRoot, adapter: strings.TrimSpace(b.Capability.Adapter)}, nil
}

// routerReadTargetForTurn 从工具环境取当前授权目标；没有任务上下文或边界未配置都拒绝。
func (e *routerToolEnv) routerReadTargetForTurn() (*routerReadTarget, error) {
	if e == nil {
		return nil, ErrRouterReadDisabled
	}
	if e.readTarget != nil {
		return e.readTarget, nil
	}
	if e.brief == nil || strings.TrimSpace(e.brief.Task.ID) == "" {
		return nil, errors.New("router read boundary: no task for this turn")
	}
	return e.readBoundary.authorize(e.brief)
}
