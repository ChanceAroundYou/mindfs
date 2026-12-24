package kanban

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/fs"
)

// TestLCRouterReadBoundary 是 Project Router 2c 的验收测试：授权对象可读固定只读
// 面（文件片段 / Git 差异 / 日志 / 关联会话 / 资源），越界、符号链接、敏感内容、
// 超限和跨项目引用被拒绝，任意命令与写文件工具不存在于 Router 工具面。
func TestLCRouterReadBoundary(t *testing.T) {
	f := newLCReadFixture(t)

	t.Run("surface_has_fixed_read_tools_only", func(t *testing.T) {
		lookup := routerToolLookup((&routerToolEnv{}).tools())
		for _, name := range []string{
			"router_read_file", "router_read_git_diff", "router_read_log", "router_read_resource",
		} {
			spec, ok := lookup[name]
			if !ok {
				t.Fatalf("router read boundary tool %q is not exposed", name)
			}
			if spec.Class != RouterToolRead || spec.Mutability != RouterToolReadOnly {
				t.Fatalf("%s class=%v mutability=%v, want read-only", name, spec.Class, spec.Mutability)
			}
		}
		for _, forbidden := range []string{
			"router_exec", "router_run_command", "router_shell", "router_write_file",
			"router_edit_file", "router_command",
		} {
			if _, ok := lookup[forbidden]; ok {
				t.Fatalf("router tool surface exposes forbidden tool %q", forbidden)
			}
		}
	})

	t.Run("authorized_reads", func(t *testing.T) {
		out, err := lcCall(t, f.env, "router_read_file", map[string]any{"path": "docs/guide.md"})
		if err != nil {
			t.Fatalf("read authorized file: %v", err)
		}
		payload := lcPayload(t, out)
		if got := payload["content"]; got != "Hello authorized boundary\nSecond line.\n" {
			t.Fatalf("file content = %q", got)
		}
		if payload["truncated"] != false || payload["path"] != "docs/guide.md" {
			t.Fatalf("file payload = %+v", payload)
		}

		bigBody := strings.Repeat("0123456789abcdef", 200)
		out, err = lcCall(t, f.env, "router_read_file", map[string]any{"path": "docs/big.txt", "max_bytes": 64})
		if err != nil {
			t.Fatalf("read file fragment: %v", err)
		}
		payload = lcPayload(t, out)
		if payload["content"] != bigBody[:64] || payload["truncated"] != true || payload["next_offset"] != float64(64) {
			t.Fatalf("first fragment payload = %+v", payload)
		}
		out, err = lcCall(t, f.env, "router_read_file", map[string]any{"path": "docs/big.txt", "offset": 64, "max_bytes": 64})
		if err != nil {
			t.Fatalf("read second fragment: %v", err)
		}
		if got := lcPayload(t, out)["content"]; got != bigBody[64:128] {
			t.Fatalf("second fragment = %q, want %q", got, bigBody[64:128])
		}

		out, err = lcCall(t, f.env, "router_read_log", map[string]any{"path": "logs/app.log", "max_bytes": 64})
		if err != nil {
			t.Fatalf("read authorized log: %v", err)
		}
		payload = lcPayload(t, out)
		logText, _ := payload["content"].(string)
		if !strings.Contains(logText, "tail-log-marker") || strings.Contains(logText, "head-log-marker") || payload["truncated"] != true {
			t.Fatalf("log tail payload = %+v", payload)
		}

		out, err = lcCall(t, f.env, "router_read_resource", map[string]any{"kind": "scope"})
		if err != nil {
			t.Fatalf("read resource scope: %v", err)
		}
		payload = lcPayload(t, out)
		if payload["root_id"] != "wf-comment-root" || payload["project_id"] != f.projectID ||
			payload["task_id"] != f.taskID || payload["adapter"] != "claude-code" ||
			payload["write"] != false || payload["arbitrary_command"] != false {
			t.Fatalf("scope payload = %+v", payload)
		}
		for _, kind := range []string{"worktree", "task"} {
			out, err = lcCall(t, f.env, "router_read_resource", map[string]any{"kind": kind})
			if err != nil {
				t.Fatalf("read resource %s: %v", kind, err)
			}
			payload = lcPayload(t, out)
			if payload["task_id"] != f.taskID || payload["root_id"] != "wf-comment-root" {
				t.Fatalf("%s payload = %+v", kind, payload)
			}
		}

		out, err = lcCall(t, f.env, "router_read_node_session", map[string]any{"session_key": "sess-lc-node"})
		if err != nil {
			t.Fatalf("read related session: %v", err)
		}
		if !strings.Contains(out, "授权会话内容") || !strings.Contains(out, "sess-lc-node") {
			t.Fatalf("session payload = %q", out)
		}
		if _, err := lcCall(t, f.env, "router_read_node_session", map[string]any{"session_key": "sess-foreign"}); err == nil {
			t.Fatal("foreign session was accepted")
		}
	})

	t.Run("default_closed_and_capability_recheck", func(t *testing.T) {
		toolArgs := map[string]any{
			"router_read_file":     map[string]any{"path": "docs/guide.md"},
			"router_read_log":      map[string]any{"path": "logs/app.log"},
			"router_read_git_diff": map[string]any{"path": "src/app.txt"},
			"router_read_resource": map[string]any{"kind": "scope"},
		}
		noBoundary := f.cloneEnv()
		noBoundary.readBoundary = nil
		for name, args := range toolArgs {
			_, err := lcCall(t, noBoundary, name, args)
			lcWantErr(t, err, ErrRouterReadDisabled)
		}
		unauthorized := f.cloneEnv()
		unauthorized.readBoundary.Authorization.Authorized = false
		for name, args := range toolArgs {
			_, err := lcCall(t, unauthorized, name, args)
			lcWantErr(t, err, ErrRouterReadUnauthorized)
		}
		if _, err := lcCall(t, unauthorized, "router_read_node_session", nil); err == nil {
			t.Fatal("unauthorized boundary accepted session read")
		}
		expired := f.cloneEnv()
		expired.readBoundary.Authorization.ExpiresAt = f.clock
		_, err := lcCall(t, expired, "router_read_file", map[string]any{"path": "docs/guide.md"})
		lcWantErr(t, err, ErrRouterReadUnauthorized)

		rootSymlink := f.cloneEnv()
		rootSymlink.readBoundary.Authorization.RootPath = "/"
		_, err = lcCall(t, rootSymlink, "router_read_file", map[string]any{"path": "docs/guide.md"})
		lcWantErr(t, err, ErrRouterReadOutOfRoot)

		mutations := map[string]func(*RouterReadCapability){
			"unverified":      func(c *RouterReadCapability) { c.Verified = false },
			"no_adapter":      func(c *RouterReadCapability) { c.Adapter = "" },
			"no_verified_at":  func(c *RouterReadCapability) { c.VerifiedAt = time.Time{} },
			"no_tool_policy":  func(c *RouterReadCapability) { c.ToolPolicyEnforced = false },
			"no_isolated_cwd": func(c *RouterReadCapability) { c.WorkingDirectoryIsolated = false },
			"builtin_enabled": func(c *RouterReadCapability) { c.BuiltinToolsDisabled = false },
			"external_on":     func(c *RouterReadCapability) { c.ExternalToolsDisabled = false },
		}
		for _, mutate := range mutations {
			env := f.cloneEnv()
			mutate(&env.readBoundary.Capability)
			_, err := lcCall(t, env, "router_read_file", map[string]any{"path": "docs/guide.md"})
			lcWantErr(t, err, ErrRouterReadCapabilityUnverified)
			_, err = lcCall(t, env, "router_read_node_session", map[string]any{"session_key": "sess-lc-node"})
			lcWantErr(t, err, ErrRouterReadCapabilityUnverified)
		}
	})

	t.Run("root_symlink_rejected", func(t *testing.T) {
		link := filepath.Join(t.TempDir(), "root-link")
		if err := os.Symlink(f.rootPath, link); err != nil {
			t.Fatalf("symlink root: %v", err)
		}
		env := f.cloneEnv()
		env.readBoundary.Authorization.RootPath = link
		_, err := lcCall(t, env, "router_read_file", map[string]any{"path": "docs/guide.md"})
		lcWantErr(t, err, ErrRouterReadSymlink)
	})

	t.Run("out_of_root_symlink_sensitive_size_binary", func(t *testing.T) {
		for _, path := range []string{"../outside.txt", "docs/../../outside.txt", "/etc/passwd", `docs\guide.md`} {
			_, err := lcCall(t, f.env, "router_read_file", map[string]any{"path": path})
			lcWantErr(t, err, ErrRouterReadOutOfRoot)
		}
		for _, path := range []string{"docs/escape.txt", "linked/guide.md"} {
			_, err := lcCall(t, f.env, "router_read_file", map[string]any{"path": path})
			lcWantErr(t, err, ErrRouterReadSymlink)
		}
		for _, path := range []string{
			".env", "docs/.env.local", "secrets/token.txt", "docs/auth.json",
			"docs/id_rsa", "docs/key.pem", ".git/config", ".mindfs/anything",
		} {
			_, err := lcCall(t, f.env, "router_read_file", map[string]any{"path": path})
			lcWantErr(t, err, ErrRouterReadSensitive)
		}
		_, err := lcCall(t, f.env, "router_read_file", map[string]any{"path": "docs/blob.bin"})
		lcWantErr(t, err, ErrRouterReadBinary)
		_, err = lcCall(t, f.env, "router_read_file", map[string]any{"path": "docs/big.txt", "max_bytes": routerReadFileMaxBytes + 1})
		lcWantErr(t, err, ErrRouterReadTooLarge)
		_, err = lcCall(t, f.env, "router_read_file", map[string]any{"path": "docs/big.txt", "offset": -1})
		lcWantAnyErr(t, err)

		_, err = lcCall(t, f.env, "router_read_log", map[string]any{"path": "docs/guide.md"})
		lcWantAnyErr(t, err)
		_, err = lcCall(t, f.env, "router_read_log", map[string]any{"path": "../outside.log"})
		lcWantErr(t, err, ErrRouterReadOutOfRoot)
		_, err = lcCall(t, f.env, "router_read_log", map[string]any{"path": "logs/link.log"})
		lcWantErr(t, err, ErrRouterReadSymlink)
		_, err = lcCall(t, f.env, "router_read_log", map[string]any{"path": ".env.log"})
		lcWantErr(t, err, ErrRouterReadSensitive)
		_, err = lcCall(t, f.env, "router_read_log", map[string]any{"path": "logs/app.log", "max_bytes": routerReadLogMaxBytes + 1})
		lcWantErr(t, err, ErrRouterReadTooLarge)
	})

	t.Run("sensitive_content_redacted_everywhere", func(t *testing.T) {
		notesPath := filepath.Join(f.rootPath, "docs", "notes.md")
		secretBody := "Safe notes initial\nAPI_KEY=supersecretvalue123456\n-----BEGIN PRIVATE KEY-----\nMIIFakeKeyMaterial\n-----END PRIVATE KEY-----\n"
		if err := os.WriteFile(notesPath, []byte(secretBody), 0o644); err != nil {
			t.Fatalf("write notes secret: %v", err)
		}
		out, err := lcCall(t, f.env, "router_read_file", map[string]any{"path": "docs/notes.md"})
		if err != nil {
			t.Fatalf("read redacted file: %v", err)
		}
		if strings.Contains(out, "supersecretvalue123456") || strings.Contains(out, "MIIFakeKeyMaterial") || !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("file secret leaked or not redacted: %q", out)
		}
		payload := lcPayload(t, out)
		if payload["redacted"] != true {
			t.Fatalf("redacted flag = %v", payload["redacted"])
		}
		out, err = lcCall(t, f.env, "router_read_log", map[string]any{"path": "logs/secure.log"})
		if err != nil {
			t.Fatalf("read redacted log: %v", err)
		}
		if strings.Contains(out, "logsupersecret123456") || !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("log secret leaked or not redacted: %q", out)
		}
		out, err = lcCall(t, f.env, "router_read_git_diff", map[string]any{"path": "docs/notes.md"})
		if err != nil {
			t.Fatalf("read redacted git diff: %v", err)
		}
		if strings.Contains(out, "supersecretvalue123456") || strings.Contains(out, "MIIFakeKeyMaterial") || !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("diff secret leaked or not redacted: %q", out)
		}
	})

	t.Run("git_diff_authorized_and_bounded", func(t *testing.T) {
		out, err := lcCall(t, f.env, "router_read_git_diff", map[string]any{"path": "src/app.txt"})
		if err != nil {
			t.Fatalf("working diff: %v", err)
		}
		payload := lcPayload(t, out)
		content, _ := payload["content"].(string)
		if !strings.Contains(content, "line three") || payload["path"] != "src/app.txt" {
			t.Fatalf("working diff payload = %+v", payload)
		}
		out, err = lcCall(t, f.env, "router_read_git_diff", map[string]any{"path": "src/commit.txt", "commit": f.commit2})
		if err != nil {
			t.Fatalf("commit diff: %v", err)
		}
		if content, _ := lcPayload(t, out)["content"].(string); !strings.Contains(content, "commit two line") {
			t.Fatalf("commit diff content = %q", content)
		}
		out, err = lcCall(t, f.env, "router_read_git_diff", map[string]any{"path": "src/big.txt"})
		if err != nil {
			t.Fatalf("big diff: %v", err)
		}
		payload = lcPayload(t, out)
		content, _ = payload["content"].(string)
		if payload["truncated"] != true || len(content) > routerReadGitDiffMaxBytes {
			t.Fatalf("big diff not bounded: len=%d payload_truncated=%v", len(content), payload["truncated"])
		}
		for _, bad := range []string{"HEAD", "-p", "deadbeef"} {
			_, err = lcCall(t, f.env, "router_read_git_diff", map[string]any{"path": "src/app.txt", "commit": bad})
			lcWantAnyErr(t, err)
		}
		_, err = lcCall(t, f.env, "router_read_git_diff", map[string]any{"path": "docs/escape.txt"})
		lcWantErr(t, err, ErrRouterReadSymlink)
		_, err = lcCall(t, f.env, "router_read_git_diff", map[string]any{"path": ".env"})
		lcWantErr(t, err, ErrRouterReadSensitive)
		subRoot := f.cloneEnv()
		subRoot.readBoundary.Authorization.RootPath = filepath.Join(f.rootPath, "docs")
		_, err = lcCall(t, subRoot, "router_read_git_diff", map[string]any{"path": "notes.md"})
		lcWantErr(t, err, ErrRouterReadOutOfRoot)
	})

	t.Run("cross_project_and_write_rejected", func(t *testing.T) {
		otherRoot := fs.NewRootInfo("root-lc-other", "root-lc-other", t.TempDir())
		otherStore, newStoreErr := NewTaskStore(otherRoot)
		if newStoreErr != nil {
			t.Fatalf("NewTaskStore other: %v", newStoreErr)
		}
		t.Cleanup(func() { _ = otherStore.Close() })
		ctx := context.Background()
		if _, err := otherStore.CreateTask(ctx, Task{ID: "task-lc-other", RootID: otherRoot.ID, Status: StatusPending},
			TaskEvent{ID: "task-lc-other-event", TaskID: "task-lc-other", Type: "created"}); err != nil {
			t.Fatalf("CreateTask other: %v", err)
		}
		otherTask, err := otherStore.GetTask(ctx, "task-lc-other")
		if err != nil {
			t.Fatalf("GetTask other: %v", err)
		}
		otherBrief := briefFor(t, otherStore, otherTask.ID)
		crossEnv := f.cloneEnv()
		crossEnv.brief = otherBrief
		crossEnv.store = otherStore
		_, err = lcCall(t, crossEnv, "router_read_file", map[string]any{"path": "docs/guide.md"})
		lcWantErr(t, err, ErrRouterReadCrossProject)
		_, err = lcCall(t, crossEnv, "router_read_resource", map[string]any{"kind": "scope"})
		lcWantErr(t, err, ErrRouterReadCrossProject)
		_, err = lcCall(t, crossEnv, "router_read_node_session", map[string]any{"session_key": "sess-lc-node"})
		lcWantErr(t, err, ErrRouterReadCrossProject)
		for _, args := range []map[string]any{
			{"kind": "scope", "root_id": otherRoot.ID},
			{"kind": "scope", "project_id": "other-project"},
			{"kind": "scope", "task_id": otherTask.ID},
		} {
			_, err = lcCall(t, f.env, "router_read_resource", args)
			lcWantErr(t, err, ErrRouterReadCrossProject)
		}
		_, err = lcCall(t, f.env, "router_read_resource", map[string]any{"kind": "unknown"})
		lcWantAnyErr(t, err)

		guidePath := filepath.Join(f.rootPath, "docs", "guide.md")
		before, err := os.ReadFile(guidePath)
		if err != nil {
			t.Fatalf("read guide before: %v", err)
		}
		for _, raw := range []string{
			`{"path":"docs/guide.md","content":"overwrite"}`,
			`{"path":"docs/guide.md","write":true}`,
			`{"path":"docs/guide.md","command":"rm -rf /"}`,
		} {
			_, err = lcCall(t, f.env, "router_read_file", json.RawMessage(raw))
			lcWantAnyErr(t, err)
		}
		_, err = lcCall(t, f.env, "router_read_resource", json.RawMessage(`{"kind":"scope","body":"overwrite"}`))
		lcWantAnyErr(t, err)
		_, err = lcCall(t, f.env, "router_read_log", json.RawMessage(`{"path":"logs/app.log","append":"x"}`))
		lcWantAnyErr(t, err)
		after, err := os.ReadFile(guidePath)
		if err != nil {
			t.Fatalf("read guide after: %v", err)
		}
		if string(before) != string(after) {
			t.Fatalf("read tool modified file: before=%q after=%q", before, after)
		}
	})
}
