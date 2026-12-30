package kanban

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mindfs/server/internal/fs"
)

type testRoots struct {
	root fs.RootInfo
}

func (r testRoots) GetRoot(rootID string) (fs.RootInfo, error) {
	return r.root, nil
}

func (r testRoots) ListRoots() []fs.RootInfo {
	return []fs.RootInfo{r.root}
}

// fakeRunnerID 给每个 fakeRunner 一个进程内唯一的短 id，用在它建的临时目录名里。
//
// 为什么需要：所有 fakeRunner 建在同一个 os.TempDir() 下，而各自的 dirSeq 都从 1
// 起数 —— 两个不同用例的第 1 次建树会拿到完全一样的路径。撞名之后 A 用例的
// t.Cleanup 会删掉 B 用例正在用的目录，那种失败看起来跟 worktree 逻辑毫无关系。
// 带 PID + 单调计数是最低成本的错开方式（不需要 crypto/rand 那种重家伙）。
var fakeRunnerSeq atomic.Int64

func fakeRunnerID() string {
	return fmt.Sprintf("%d-%d", os.Getpid(), fakeRunnerSeq.Add(1))
}

// 残留的同名目录不能被「继承」：os.MkdirAll 撞到已存在的目录会**静默成功**，于是
// 判据「目录存在 → worktree 可用」拿到一个别的（可能是上次被 kill 的 run 留下的）
// 目录，测试照样绿 —— 那是假通过。独占创建撞名即失败，不悄悄复用。
func mkdirExclusive(path string) error {
	return os.Mkdir(path, 0o755)
}

type fakeRunner struct {
	mu                   sync.Mutex
	worktreeErr          error
	worktreeBranchMode   string
	worktreeBranch       string
	worktreeName         string
	worktreeCreateCalled bool
	// worktreeCreateCount 是 CreateTaskWorktree 的真实调用次数：幂等/重试用例
	// 不能只看 bool，否则「第二次又建了一棵」会被当成和第一次一样。
	worktreeCreateCount int
	// worktreeInfo 非零时 CreateTaskWorktree 原样返回它（不真建目录），
	// 用来模拟「建树返回成功但产出不可用」—— 判据不能只信 err == nil。
	worktreeInfo WorktreeInfo
	// createdDirs 记下 fake 真建出来的目录，由 newTestService 注册的 Cleanup 删掉。
	// 建在 os.TempDir() 下而不是 t.TempDir()：worktree 名字（task-N）跨用例会撞车，
	// t.TempDir() 每用例一个反而让「同名不同目录」这种真实情况测不到。序号见 dirSeq。
	createdDirs []string
	dirSeq      int
	// taskUpdates 记 TaskUpdated 的每次调用：广播是「状态变了界面才知道」的唯一通道。
	taskUpdates []string
	// taskUpdateStatuses 与 taskUpdates 一一对应，记每次广播时任务头携带的 status。
	// 「回答提问卡 → 卡片即时更新」的回归要点是这次广播必须带 running 而不是旧
	// 的 waiting_user，只看 store 事后状态抓不到「拿旧状态广播」这种 bug。
	taskUpdateStatuses []string
}

// recordTaskUpdate 记一次广播（任务 id），供测试断言「该播的播了、不该播的没播」。
func (r *fakeRunner) recordTaskUpdate(taskID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.taskUpdates = append(r.taskUpdates, taskID)
}

// updateCount 返回目前收到过几次广播。
func (r *fakeRunner) updateCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.taskUpdates)
}

func (r *fakeRunner) CreateTaskWorktree(ctx context.Context, rootID, name, branchMode, branch string) (WorktreeInfo, error) {
	r.mu.Lock()
	r.worktreeBranchMode = branchMode
	r.worktreeBranch = branch
	r.worktreeName = name
	r.worktreeCreateCalled = true
	r.worktreeCreateCount++
	r.mu.Unlock()
	if r.worktreeErr != nil {
		return WorktreeInfo{}, r.worktreeErr
	}
	// worktreeInfo 非零时原样返回，用来喂「建树成功但产出不可用」的形状
	// （空路径 / 指向文件）。默认零值走下面的真建目录。
	if r.worktreeInfo != (WorktreeInfo{}) {
		return r.worktreeInfo, nil
	}
	// 真跑一遍建目录：gitview.AddWorktree 建的目录是真实存在的，而任务侧现在按
	// 「目录还在不在」判 worktree 可用（原先只看字段非空）。fake 只回一个不存在的
	// 路径的话，测的是 fake 的失真而不是被测逻辑。
	//
	// 目录名带**进程内全局**序号：光用 worktree 名（task-1）在同一台机器上跨用例/跨包会撞，
	// 撞了就是「别的用例留下的目录让本用例的判据为真」—— 那种通过是假的。
	// 用包级计数器而不是每个 runner 自己的 dirSeq：每个 fakeRunner 都从 1 起数，
	// 而它们建在同一个 os.TempDir() 下，于是**两个不同用例的第 1 次建树会撞名**。
	// 撞名的后果不是报错而是更难查的静默串味：A 用例的 cleanup 删掉 B 用例正在用的目录。
	// 跨进程残留（上次 run 被 kill）同样靠它错开：进程内计数器从 1 起，但上次的
	// 目录名带的是上次的序号加随机尾巴。
	// worktreeName 仍记真名（renderWorktreeName 的断言要看它）。
	r.mu.Lock()
	r.dirSeq++
	seq := r.dirSeq
	r.mu.Unlock()
	path := filepath.Join(os.TempDir(), fmt.Sprintf("wtf-%s-%d-%s", fakeRunnerID(), seq, name))
	if err := mkdirExclusive(path); err != nil {
		return WorktreeInfo{}, fmt.Errorf("建假 worktree 目录 %s: %w", path, err)
	}
	r.mu.Lock()
	r.createdDirs = append(r.createdDirs, path)
	r.mu.Unlock()
	return WorktreeInfo{RootID: "wt-root", Path: path}, nil
}

func (r *fakeRunner) TaskUpdated(rootID string, detail TaskDetail) {
	r.recordTaskUpdate(detail.Task.ID)
	r.mu.Lock()
	r.taskUpdateStatuses = append(r.taskUpdateStatuses, detail.Task.Status)
	r.mu.Unlock()
}

// newTestService 是常见测试组合：干净的任务库 + fakeRunner。
func newTestService(t *testing.T, runner *fakeRunner) (*Service, fs.RootInfo) {
	t.Helper()
	root := fs.NewRootInfo("root", "root", t.TempDir())
	svc := NewService(testRoots{root: root})
	cleanupTestService(t, svc)
	// 写节点在缺 gate 时按设计 fail closed；测试组合不注入就会把「没有共享 gate」
	// 当成被测行为，掩盖真正的执行逻辑。
	svc.SetWriterGate(NewWriterGate())
	if runner != nil {
		svc.SetRunner(runner)
		t.Cleanup(func() {
			runner.mu.Lock()
			dirs := append([]string(nil), runner.createdDirs...)
			runner.mu.Unlock()
			for _, dir := range dirs {
				_ = os.RemoveAll(dir)
			}
		})
	}
	return svc, root
}

// waitForCondition 轮询直到 cond 为真或超时；超时视为失败（静默返回会把真超时
// 转化成下游莫名其妙的断言失败，反而更难定位）。
func waitForCondition(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("waitForCondition: timeout")
}

// kanbanTestConfigHome 是 TestMain 强制重定向的 XDG_CONFIG_HOME。任何测试，
// 即使显式清空了 MINDFS_TASK_DB_DIR，也只能解到这个测试目录下的设备库，
// 无法意外打开或写入用户的真实 task-kanban.db。
var kanbanTestConfigHome string

func TestMain(m *testing.M) {
	time.Local = time.UTC
	prevXDG, hadXDG := os.LookupEnv("XDG_CONFIG_HOME")
	configHome, err := os.MkdirTemp("", "mindfs-kanban-xdg-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "kanban test xdg config home:", err)
		os.Exit(1)
	}
	kanbanTestConfigHome = configHome
	if err := os.Setenv("XDG_CONFIG_HOME", configHome); err != nil {
		fmt.Fprintln(os.Stderr, "kanban test set XDG_CONFIG_HOME:", err)
		os.Exit(1)
	}
	cleanup := setupTestDBTemplate()
	code := m.Run()
	if err := cleanup(); err != nil {
		fmt.Fprintln(os.Stderr, "cleanup kanban test db template:", err)
		if code == 0 {
			code = 1
		}
	}
	if err := os.RemoveAll(configHome); err != nil {
		fmt.Fprintln(os.Stderr, "cleanup kanban test xdg config home:", err)
		if code == 0 {
			code = 1
		}
	}
	if hadXDG {
		_ = os.Setenv("XDG_CONFIG_HOME", prevXDG)
	} else {
		_ = os.Unsetenv("XDG_CONFIG_HOME")
	}
	os.Exit(code)
}

// setupTestDBTemplate 在测试进程内用真实迁移建一次空任务库，之后每个 NewTaskStore
// 通过 TestDBTemplateEnv 复制它，省掉逐例重跑整套 DDL 的 fsync 开销。
// 返回的 cleanup 由 TestMain 在 m.Run() 返回后调用：恢复环境变量并删除整个模板
// 目录（用例落盘的任务库也在该目录下）。
func setupTestDBTemplate() func() error {
	cleanup, err := setupTestDBTemplateAt(os.TempDir())
	if err != nil {
		panic(err)
	}
	return cleanup
}

// setupTestDBTemplateAt 在 tmpRoot 下构建模板。生产路径传 os.TempDir()；回归测试
// 显式注入受控根目录——Windows 的 os.TempDir 不读 TMPDIR，无法靠环境变量改向。
// 成功返回 cleanup；失败时已清理半建目录并返回错误，由调用方决定是否 panic。
func setupTestDBTemplateAt(tmpRoot string) (func() error, error) {
	if os.Getenv(TestDBTemplateEnv) != "" {
		return func() error { return nil }, nil
	}
	// 回收此前异常退出进程遗留的模板/xdg 目录（panic、go test 超时、kill 都跳过
	// TestMain cleanup）；尽力而为，绝不因残留目录让本次运行失败。
	sweepStaleTestFixtureDirs(tmpRoot, staleTestFixtureMaxAge)
	prevDir, hadDir := os.LookupEnv(TestTaskDBDirEnv)
	prevTpl, hadTpl := os.LookupEnv(TestDBTemplateEnv)
	var unregister func()
	dir, err := os.MkdirTemp(tmpRoot, "mindfs-kanban-template-")
	if err != nil {
		return nil, fmt.Errorf("kanban test template dir: %w", err)
	}
	cleanup := func() error {
		if unregister != nil {
			unregister()
		}
		// 先删目录再恢复环境变量：退出窗口里若有晚到写入，仍被限制在临时
		// 目录内由重试清掉，不会落到真实配置目录。
		// 每个用例的任务库都落在模板目录下；大套件退出时可能有几百上千个
		// 小库，且个别用例的后台 goroutine 会在 m.Run 返回后短暂继续落盘。
		// 给清理足够窗口（最多 60s），否则残留目录会在 /var/tmp 累积到 GB 级。
		err := removeAllWithin(dir, 60*time.Second)
		if hadDir {
			_ = os.Setenv(TestTaskDBDirEnv, prevDir)
		} else {
			_ = os.Unsetenv(TestTaskDBDirEnv)
		}
		if hadTpl {
			_ = os.Setenv(TestDBTemplateEnv, prevTpl)
		} else {
			_ = os.Unsetenv(TestDBTemplateEnv)
		}
		return err
	}
	abort := func(err error) error {
		_ = cleanup()
		return err
	}
	// 设备单库后任务库不再按 root 落盘：测试进程统一把库根指到临时目录，
	// taskDBPath 按 root 路径散列分文件，用例之间互不串数据。
	if err := os.Setenv(TestTaskDBDirEnv, dir); err != nil {
		return nil, abort(fmt.Errorf("kanban test db dir env: %w", err))
	}
	root := fs.NewRootInfo("root", "root", dir)
	store, err := NewTaskStore(root) // 模板变量尚未设置 → 走真实迁移
	if err != nil {
		return nil, abort(fmt.Errorf("kanban test template migrate: %w", err))
	}
	// 把 WAL 内容并回主库，保证只拷主文件即可自洽（默认回滚日志模式下为空操作）。
	if _, err := store.db.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		_ = store.Close()
		return nil, abort(fmt.Errorf("kanban test template checkpoint: %w", err))
	}
	if err := store.Close(); err != nil {
		return nil, abort(fmt.Errorf("kanban test template close: %w", err))
	}
	tpl, err := taskDBPath(root)
	if err != nil {
		return nil, abort(fmt.Errorf("kanban test template path: %w", err))
	}
	unregister, err = RegisterMigratedTestDB(tpl)
	if err != nil {
		return nil, abort(err)
	}
	if err := os.Setenv(TestDBTemplateEnv, tpl); err != nil {
		return nil, abort(fmt.Errorf("kanban test template env: %w", err))
	}
	return cleanup, nil
}

// realMigrate 让迁移语义专测退回真实迁移，不复用模板库（模板只有空 schema）。
func realMigrate(t *testing.T) {
	t.Helper()
	t.Setenv(TestDBTemplateEnv, "")
}

// waitAsyncWorkQuiet 在删临时目录前排空后台异步写入。顺序是「取消所有 workflow
// driver → 等活动回合退出 → 确认没有新 driver 被收尾回调唤醒」，任一环节又有
// 新 driver 就再来一轮。只等待不取消的话，任务终态后仍可能被收尾回调唤醒的
// driver 会在 TempDir 删除后写库，偶发 `directory not empty` / `readonly database`。
func (s *Service) waitAsyncWorkQuiet(ctx context.Context) error {
	sawDrive := false
	for {
		drives := s.cancelWorkflowDrives()
		if len(drives) > 0 {
			sawDrive = true
		}
		for _, d := range drives {
			select {
			case <-d.done:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if err := s.WaitActivityTurnsIdle(ctx); err != nil {
			return err
		}
		s.mu.Lock()
		remaining := len(s.workflowDrives)
		s.mu.Unlock()
		if remaining > 0 {
			continue
		}
		if !sawDrive {
			return nil
		}
		// 给收尾回调一拍，确认没有在途唤醒再返回。
		select {
		case <-time.After(10 * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
		s.mu.Lock()
		remaining = len(s.workflowDrives)
		s.mu.Unlock()
		if remaining == 0 {
			return nil
		}
	}
}

// cancelWorkflowDrives 取消当前所有 driver 并返回它们，供等待 done 使用。
func (s *Service) cancelWorkflowDrives() []*workflowDrive {
	s.mu.Lock()
	defer s.mu.Unlock()
	drives := make([]*workflowDrive, 0, len(s.workflowDrives))
	for key, d := range s.workflowDrives {
		// Repair tests reserve a slot with only a done channel. These entries
		// have no goroutine to cancel or join, unlike real workflow drivers.
		if d.cancel == nil {
			delete(s.workflowDrives, key)
			continue
		}
		d.cancel()
		drives = append(drives, d)
	}
	return drives
}

// 排空活动回合和 workflow driver 后，先关闭定时扫描，再关闭任务库。
// 重启类用例在重新打开同一个路径前也要走相同顺序。
func cleanupTestService(t *testing.T, svc *Service) {
	t.Helper()
	t.Cleanup(func() { closeTestService(t, svc) })
}

func closeTestService(t *testing.T, svc *Service) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := svc.waitAsyncWorkQuiet(ctx); err != nil {
		t.Errorf("wait async work quiet: %v", err)
	}
	svc.mu.Lock()
	routers, stores := maps.Clone(svc.routers), maps.Clone(svc.stores)
	svc.mu.Unlock()
	for _, rs := range routers {
		rs.Close()
	}
	for _, store := range stores {
		if err := store.Close(); err != nil {
			t.Errorf("close task store: %v", err)
		}
	}
}

// ── worktree 目录消失后的行为 ─────────────────────────────────────
//
// 背景：WorktreePath 全仓只有 ensureTaskWorktree 一处写入，目录却可能事后被删
// （DELETE /api/git/worktrees、wt-finish.sh cleanup、手工 rm），没人清这个字段。
// 原先拿「字段非空」当「目录存在」，于是失效路径一路流到 agent 启动才报 chdir 错。
