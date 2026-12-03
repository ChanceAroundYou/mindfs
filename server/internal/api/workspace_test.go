package api

import (
	"bytes"
	"fmt"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
)

type fakeWorkspaceProvider struct {
	primary  string
	contexts map[string]*AppContext
}

func (f *fakeWorkspaceProvider) Workspace(userID string) (*AppContext, error) {
	if userID == "" {
		userID = f.primary
	}
	ctx, ok := f.contexts[userID]
	if !ok {
		// 必须包 ErrUnknownUser：ScopedRouter 靠它把「账户不存在」映射成 404。
		// 真实 provider（server/app/workspace.go）只在**本机账户被删**时才包它
		// （有数据目录但不在账户表）；单纯是别的机器的账户会返回空工作区，
		// 不是 404——别把两者混起来。
		return nil, fmt.Errorf("%w: %s", ErrUnknownUser, userID)
	}
	return ctx, nil
}

func (f *fakeWorkspaceProvider) PrimaryUserID() string { return f.primary }

// 每账户必须拿到独立的 handler / AppContext / StreamHub —— 这是 WS 广播隔离的根据。
// 漏掉任何一层，B 账户就能实时收到 A 账户的事件。
func TestScopedRouterIsolatesAccounts(t *testing.T) {
	primaryCtx := &AppContext{}
	otherCtx := &AppContext{}
	provider := &fakeWorkspaceProvider{
		primary:  "u_primary",
		contexts: map[string]*AppContext{"u_primary": primaryCtx, "u_other": otherCtx},
	}

	var mu sync.Mutex
	var seen []*AppContext
	router := NewScopedRouter(provider, func(ctx *AppContext) http.Handler {
		mu.Lock()
		seen = append(seen, ctx)
		mu.Unlock()
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	})

	serve := func(target string) int {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		return rec.Code
	}

	if code := serve("/api/dirs?user=u_primary"); code != http.StatusOK {
		t.Fatalf("primary request = %d, want 200", code)
	}
	if code := serve("/api/dirs?user=u_other"); code != http.StatusOK {
		t.Fatalf("other request = %d, want 200", code)
	}
	// 同一个账户再来一次：必须复用同一个 handler，不能每次重建
	if code := serve("/api/dirs?user=u_other"); code != http.StatusOK {
		t.Fatalf("other repeat = %d, want 200", code)
	}

	mu.Lock()
	built := append([]*AppContext(nil), seen...)
	mu.Unlock()
	if len(built) != 2 {
		t.Fatalf("built %d workspaces, want 2 (one per account, cached)", len(built))
	}
	if built[0] == built[1] {
		t.Fatal("both accounts got the same AppContext")
	}
	if built[0].GetSessionStreamHub() == built[1].GetSessionStreamHub() {
		t.Fatal("accounts share a StreamHub: 广播会跨账户泄漏")
	}
}

// 没带 user= 的请求（CLI / 定时任务 / 老客户端）必须落到主账户。
func TestScopedRouterFallsBackToPrimary(t *testing.T) {
	primaryCtx := &AppContext{}
	provider := &fakeWorkspaceProvider{
		primary:  "u_primary",
		contexts: map[string]*AppContext{"u_primary": primaryCtx},
	}
	var got *AppContext
	router := NewScopedRouter(provider, func(ctx *AppContext) http.Handler {
		got = ctx
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	})

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/dirs", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got != primaryCtx {
		t.Fatal("request without user= did not fall back to the primary account")
	}
}

// 声明了不存在的账户 → 404，让前端知道该重新登录，而不是静默落到别人的数据上。
func TestScopedRouterRejectsUnknownAccount(t *testing.T) {
	provider := &fakeWorkspaceProvider{
		primary:  "u_primary",
		contexts: map[string]*AppContext{"u_primary": {}},
	}
	router := NewScopedRouter(provider, func(*AppContext) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	})

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/dirs?user=u_missing", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 (body=%s)", rec.Code, rec.Body.String())
	}
}

func TestRequestUserIDPrefersQuery(t *testing.T) {
	provider := &fakeWorkspaceProvider{primary: "u_primary"}
	r := httptest.NewRequest(http.MethodGet, "/api/dirs?user=u_x", nil)
	if got := RequestUserID(r, provider); got != "u_x" {
		t.Fatalf("RequestUserID = %q, want u_x", got)
	}
	r = httptest.NewRequest(http.MethodGet, "/api/dirs", nil)
	if got := RequestUserID(r, provider); got != "u_primary" {
		t.Fatalf("RequestUserID = %q, want u_primary", got)
	}
}

func TestAPIHandlersDoNotConstructAppContextDirectly(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		content, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if regexp.MustCompile(`\b(?:&\s*)?AppContext\s*\{`).Match(content) {
			t.Errorf("%s constructs AppContext directly; use the scoped workspace provider", name)
		}
	}
}

// TestAllGoFilesStayBelowTheHardLine 是 file-size.md「500 行硬线」的执行门禁。
//
// 存量按 docs/agent/rules/backend/file-size-baseline.txt 走棘轮：基线内文件只能
// 保持或变短，基线外文件一律 <=500。文件变短或消失后必须同提交下调基线，否则
// 这里报「基线过期」——避免基线长期高于实际值、给后续增长留暗门。
func TestAllGoFilesStayBelowTheHardLine(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	const hardLine = 500
	baseline, err := loadGoSizeBaseline(filepath.Join(root, "docs", "agent", "rules", "backend", "file-size-baseline.txt"))
	if err != nil {
		t.Fatalf("load baseline: %v", err)
	}
	var violations []string
	for _, dir := range []string{"cli", "server"} {
		base := filepath.Join(root, dir)
		err := filepath.WalkDir(base, func(file string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				return nil
			}
			if !strings.HasSuffix(file, ".go") {
				return nil
			}
			content, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			lines := bytes.Count(content, []byte{'\n'})
			rel, err := filepath.Rel(root, file)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			limit, ok := baseline[rel]
			if ok {
				if lines > limit {
					violations = append(violations, fmt.Sprintf("%s: %d lines > baseline %d", rel, lines, limit))
				} else if lines < limit {
					violations = append(violations, fmt.Sprintf("%s: %d lines < baseline %d (lower the baseline in the same commit)", rel, lines, limit))
				}
				delete(baseline, rel)
				return nil
			}
			if lines > hardLine {
				violations = append(violations, fmt.Sprintf("%s: %d lines > %d", rel, lines, hardLine))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for rel := range baseline {
		violations = append(violations, fmt.Sprintf("%s: baseline entry no longer matches a file", rel))
	}
	if len(violations) > 0 {
		t.Fatalf("Go file size ratchet violations:\n%s", strings.Join(violations, "\n"))
	}
}

func loadGoSizeBaseline(path string) (map[string]int, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	baseline := map[string]int{}
	for _, line := range strings.Split(string(content), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return nil, fmt.Errorf("bad baseline line %q", line)
		}
		var lines int
		if _, err := fmt.Sscanf(fields[0], "%d", &lines); err != nil {
			return nil, fmt.Errorf("bad baseline line %q: %w", line, err)
		}
		baseline[fields[1]] = lines
	}
	return baseline, nil
}

// TestUsecaseLayerImportBoundary 钉住应用层与传输层的方向：
//   - api/usecase 不得反向导入 api；
//   - 只有 api 与 app 可以导入 api/usecase。
//
// controlsync / scheduled 的两条反向边是 Phase 2 的清理目标；清理前用基线
// 显式列出，新增反向边立即失败，清理后删掉基线行即可收紧。
func TestUsecaseLayerImportBoundary(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	const (
		transportPkg = "mindfs/server/internal/api"
		usecasePkg   = "mindfs/server/internal/api/usecase"
	)
	allowedUsecaseImporters := map[string]bool{
		"server/internal/controlsync/domain_prompts.go":      true,
		"server/internal/controlsync/domain_prompts_test.go": true,
		"server/internal/scheduled/tasks_service.go":         true,
		"server/internal/scheduled/workflow_runner_test.go":  true,
	}
	var violations []string
	seen := map[string]bool{}
	for _, dir := range []string{"cli", "server"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(file string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() || !strings.HasSuffix(file, ".go") {
				return nil
			}
			rel, err := filepath.Rel(root, file)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			imports, err := parseGoImports(file)
			if err != nil {
				return err
			}
			for _, imp := range imports {
				if strings.HasPrefix(rel, "server/internal/api/usecase/") && imp == transportPkg {
					violations = append(violations, fmt.Sprintf("%s imports transport package %s", rel, transportPkg))
				}
				if imp != usecasePkg {
					continue
				}
				if strings.HasPrefix(rel, "server/internal/api/") || strings.HasPrefix(rel, "server/app/") {
					continue
				}
				if allowedUsecaseImporters[rel] {
					seen[rel] = true
					continue
				}
				violations = append(violations, fmt.Sprintf("%s imports application package %s", rel, usecasePkg))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for rel := range allowedUsecaseImporters {
		if !seen[rel] {
			violations = append(violations, fmt.Sprintf("%s: import-boundary baseline entry is stale", rel))
		}
	}
	if len(violations) > 0 {
		t.Fatalf("usecase import boundary violations:\n%s", strings.Join(violations, "\n"))
	}
}

func parseGoImports(file string) ([]string, error) {
	content, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	parsed, err := parser.ParseFile(token.NewFileSet(), file, content, parser.ImportsOnly)
	if err != nil {
		return nil, err
	}
	imports := make([]string, 0, len(parsed.Imports))
	for _, spec := range parsed.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil, err
		}
		imports = append(imports, path)
	}
	return imports, nil
}
