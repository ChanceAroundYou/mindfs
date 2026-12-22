package claude

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	agenttypes "mindfs/server/internal/agent/types"
)

// Claude CLI 的 EnterWorktree 等目录切换会把会话转录搬到新 cwd 对应的项目目录
// （例如 <repo>/.claude/worktrees/<name>），该目录既不是 rootPath 也不是
// rootPath/.worktree/*。fork 定位必须仍能按绑定里的会话 ID 找到转录，
// 否则 fork 报 external session not found（2026-12-22 wind-farm-blender fork 失败根因）。
func TestClaudeResolveForkPointFindsRelocatedTranscript(t *testing.T) {
	projectsDir := withForkFixtureHome(t)
	rootPath := "/home/nnb/projects/wind-diff-world-model/extern/wind-farm-blender"
	relocatedCwd := "/home/nnb/projects/wind-diff-world-model/.claude/worktrees/wind-job-orchestrator"
	sessionID := "5b3f4c16-6353-4b37-802b-87f64c702d16"
	relocatedDir := filepath.Join(projectsDir, claudeProjectDirName(relocatedCwd))
	if err := os.MkdirAll(relocatedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(relocatedDir, sessionID+".jsonl")
	for _, entry := range []map[string]any{
		// 转录首部仍是原 cwd（搬家前写的），搬家后追加条目才带新 cwd。
		withForkIdentity(userForkEntry("u1", "2026-12-19T18:21:13Z", "第一个问题", false), rootPath, sessionID),
		withForkIdentity(assistantForkEntry("a1", "2026-12-19T18:21:20Z", "第一个回答"), rootPath, sessionID),
		withForkIdentity(assistantForkEntry("a2", "2026-12-22T01:43:59Z", "第二个回答"), relocatedCwd, sessionID),
	} {
		writeForkFixtureEntry(t, path, entry)
	}

	imp := NewImporter(ImporterOptions{AgentName: "claude"})
	out, err := imp.ResolveForkPointByAgentTurnIndex(context.Background(), agenttypes.ResolveForkPointInput{
		RootPath:        rootPath,
		AgentSessionID:  sessionID,
		AgentTurnIndex:  2,
		TargetTimestamp: mustParseForkTime(t, "2026-12-22T01:44:00Z"),
	})
	if err != nil {
		t.Fatalf("ResolveForkPointByAgentTurnIndex(relocated transcript) failed: %v", err)
	}
	if out.AgentSessionID != sessionID || out.ClaudeMessageUUID != "a2" {
		t.Fatalf("fork point = %#v, want uuid a2 for %s", out, sessionID)
	}
}

// 旧索引路径被搬走后不能当成命中：导入应按会话 ID 重新定位新路径，
// 并把游标 SourcePath 更新到新文件，从已提交偏移继续增量读。
func TestImportExternalSessionFollowsRelocatedTranscript(t *testing.T) {
	projectsDir := withForkFixtureHome(t)
	rootPath := "/home/nnb/projects/wind-diff-world-model/extern/wind-farm-blender"
	relocatedCwd := "/home/nnb/projects/wind-diff-world-model/.claude/worktrees/wind-job-orchestrator"
	sessionID := "6c4f2d17-4444-4b38-9c34-bf404058c444"
	oldPath := filepath.Join(projectsDir, claudeProjectDirName(rootPath), sessionID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(oldPath), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []map[string]any{
		withForkIdentity(userForkEntry("u1", "2026-12-19T18:21:13Z", "第一个问题", false), rootPath, sessionID),
		withForkIdentity(assistantForkEntry("a1", "2026-12-19T18:21:20Z", "第一个回答"), rootPath, sessionID),
	} {
		writeForkFixtureEntry(t, oldPath, entry)
	}
	imp := NewImporter(ImporterOptions{AgentName: "claude"})
	first, err := imp.ImportExternalSession(context.Background(), agenttypes.ImportExternalSessionInput{
		RootPath:       rootPath,
		AgentSessionID: sessionID,
	})
	if err != nil {
		t.Fatalf("first import failed: %v", err)
	}

	newPath := filepath.Join(projectsDir, claudeProjectDirName(relocatedCwd), sessionID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(newPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(oldPath, newPath); err != nil {
		t.Fatalf("relocate transcript: %v", err)
	}
	for _, entry := range []map[string]any{
		withForkIdentity(userForkEntry("u2", "2026-12-22T01:43:49Z", "搬家后的问题", false), relocatedCwd, sessionID),
		withForkIdentity(assistantForkEntry("a2", "2026-12-22T01:44:00Z", "搬家后的回答"), relocatedCwd, sessionID),
	} {
		writeForkFixtureEntry(t, newPath, entry)
	}

	second, err := imp.ImportExternalSession(context.Background(), agenttypes.ImportExternalSessionInput{
		RootPath:       rootPath,
		AgentSessionID: sessionID,
		Cursor:         first.Cursor,
	})
	if err != nil {
		t.Fatalf("import after relocation failed: %v", err)
	}
	if filepath.Clean(second.Cursor.SourcePath) != filepath.Clean(newPath) {
		t.Fatalf("cursor source path = %q, want relocated path %q", second.Cursor.SourcePath, newPath)
	}
	if second.Cursor.CommittedOffset <= first.Cursor.CommittedOffset {
		t.Fatalf("committed offset did not advance after relocation: first=%d second=%d", first.Cursor.CommittedOffset, second.Cursor.CommittedOffset)
	}
	foundNew := false
	for _, exchange := range second.Exchanges {
		if strings.Contains(exchange.Content, "第一个") {
			t.Fatalf("relocation replayed already-committed exchange: %q", exchange.Content)
		}
		if strings.Contains(exchange.Content, "搬家后") {
			foundNew = true
		}
	}
	if !foundNew {
		t.Fatalf("relocation import missed new exchanges: %#v", second.Exchanges)
	}
}
