package usecase

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	rootfs "mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

// 全新会话的第一轮不该拿到「本会话从别处迁移而来」的提示。
//
// LinesBeforeThisTurn 首轮的真实值恰好是 0。把它当零值哨兵（`> 0` 才采信）会让首轮
// 回退到 len(Exchanges)=1，而 agent 一个字都还没看过 → delta=1>0，提示照发。agent 于是
// 被要求「先读回自己的历史」，读到的是用户刚发的那一条 —— 正是「无意义的 read」。
func TestPrependSwitchHintIsNotInjectedOnFirstTurn(t *testing.T) {
	rootDir := t.TempDir()
	manager := session.NewManager(rootfs.NewRootInfo("mindfs", "mindfs", rootDir))
	created, err := manager.Create(context.Background(), session.CreateInput{
		Type: session.TypeChat,
		Name: "Task",
	})
	if err != nil {
		t.Fatalf("Create session: %v", err)
	}
	// 本轮 user 行在回合开始前已落盘，Exchanges 里已有它。
	created.Exchanges = append(created.Exchanges, session.Exchange{Role: "user", LegacyContent: "hi"})

	service := &Service{}
	linesBefore := 0
	got := service.BuildPrompt(BuildPromptInput{
		Session:             created,
		Manager:             manager,
		Agent:               "claude",
		Message:             "hi",
		LinesBeforeThisTurn: &linesBefore,
	})
	if strings.Contains(got, "This session was migrated from elsewhere.") {
		t.Fatalf("first turn of a new session got the migration hint: %q", got)
	}
	if !strings.Contains(got, "hi") {
		t.Fatalf("user message lost: %q", got)
	}
}

// 回合结束时记 AgentCtxSeq 必须把本轮 user 行算进去。
//
// 时序（SendMessage 内）：linesBeforeThisTurn=N → persistUserTurnExchange 落 N+1
// → AddExchangeForAgent 落 N+2 → UpdateAgentState 记「已落盘总行数」N+2。少记则下一轮
// prependSwitchHint 的 delta 恒 > 0，切 agent 提示在每个正常回合都被重复注入，
// 而不是只在真切换时出现。
func TestPrependSwitchHintIsInjectedOncePerRealSwitch(t *testing.T) {
	rootDir := t.TempDir()
	manager := session.NewManager(rootfs.NewRootInfo("mindfs", "mindfs", rootDir))
	created, err := manager.Create(context.Background(), session.CreateInput{
		Type: session.TypeChat,
		Name: "Task",
	})
	if err != nil {
		t.Fatalf("Create session: %v", err)
	}

	sess := created
	service := &Service{}
	const agentName = "claude"

	// 两轮对话：每轮 user 行 + agent 行各一条。回合结束时 agent 看到的行数按
	// 「user 行之前 +1」记账（对应 UpdateAgentState(linesBeforeThisTurn+1)）。
	total := 0
	agentSeen := 0
	agentInjected := 0
	for turn := 0; turn < 2; turn++ {
		linesBeforeThisTurn := total
		// 本轮 user 行落盘（persistUserTurnExchange）。
		total++

		got := service.BuildPrompt(BuildPromptInput{
			Session:             sess,
			Manager:             manager,
			Agent:               agentName,
			Message:             "hi",
			AgentCtxSeq:         &agentSeen,
			LinesBeforeThisTurn: &linesBeforeThisTurn,
		})
		if strings.Contains(got, "This session was migrated from elsewhere.") {
			agentInjected++
		}
		if !strings.Contains(got, "hi") {
			t.Fatalf("turn %d: user message lost from prompt: %q", turn, got)
		}

		// 助手行落盘（AddExchangeForAgent）。
		total++
		// UpdateAgentState 记 agent 已看到的行数 = 已落盘总行数（user + agent 两行）。
		agentSeen = linesBeforeThisTurn + 2
	}

	if agentInjected != 0 {
		t.Fatalf("switch hint injected %d times across 2 turns of the same agent, want 0", agentInjected)
	}
}

// 真切换时提示仍要出现，且带绝对路径 —— 这是本次修复要保住的行为。
func TestPrependSwitchHintOnAgentSwitchUsesAbsolutePath(t *testing.T) {
	rootDir := t.TempDir()
	manager := session.NewManager(rootfs.NewRootInfo("mindfs", "mindfs", rootDir))
	created, err := manager.Create(context.Background(), session.CreateInput{
		Type: session.TypeChat,
		Name: "Task",
	})
	if err != nil {
		t.Fatalf("Create session: %v", err)
	}

	service := &Service{}
	// 切到 codex：claude 只看过 1 行，会话已有 4 行 → delta=3，提示该出现。
	claudeSeen := 1
	linesBefore := 4
	got := service.BuildPrompt(BuildPromptInput{
		Session:             created,
		Manager:             manager,
		Agent:               "codex",
		Message:             "hi",
		AgentCtxSeq:         &claudeSeen,
		LinesBeforeThisTurn: &linesBefore,
	})
	if !strings.Contains(got, "This session was migrated from elsewhere.") {
		t.Fatalf("switch hint missing on real agent switch: %q", got)
	}
	wantPath := filepath.ToSlash(filepath.Join(rootDir, ".mindfs", "sessions", created.Key+".jsonl"))
	if !strings.Contains(got, wantPath) {
		t.Fatalf("switch hint does not carry absolute path %q: %q", wantPath, got)
	}
}

// 真切换时提示要指向块流，而不是 content 恒空的主日志。
//
// S2d-2 起主日志的 content 一律为空，正文只在 <key>.blocks.jsonl 里。提示若仍
// 指向主日志，agent 读完拿到一串空 content，等于没恢复上下文（甚至误判历史丢失）。
// 读取量必须换算成块行数：1 条交换行 ≈ 多个块，主日志口径的「2 行」在块流里不够。
func TestPrependSwitchHintPointsAtBlocksWhenAvailable(t *testing.T) {
	rootDir := t.TempDir()
	manager := session.NewManager(rootfs.NewRootInfo("mindfs", "mindfs", rootDir))
	created, err := manager.Create(context.Background(), session.CreateInput{
		Type: session.TypeChat,
		Name: "Task",
	})
	if err != nil {
		t.Fatalf("Create session: %v", err)
	}

	blocks := []session.Block{
		{Seq: 1, Pos: 0, Type: session.BlockTypeText, Text: "seen"},
		{Seq: 2, Pos: 0, Type: session.BlockTypeText, Text: "unseen-a"},
		{Seq: 2, Pos: 1, Type: session.BlockTypeText, Text: "unseen-b"},
		{Seq: 3, Pos: 0, Type: session.BlockTypeText, Text: "unseen-c"},
	}
	if err := manager.AppendBlocks(context.Background(), created.Key, blocks); err != nil {
		t.Fatalf("AppendBlocks: %v", err)
	}

	sess := created
	sess.Exchanges = []session.Exchange{
		{Seq: 1, Role: "user"},
		{Seq: 2, Role: "agent"},
		{Seq: 3, Role: "user"},
	}
	service := &Service{}
	claudeSeen := 1 // claude 看过 seq 1 为止
	linesBefore := 3
	got := service.BuildPrompt(BuildPromptInput{
		Session:             sess,
		Manager:             manager,
		Agent:               "codex",
		Message:             "hi",
		AgentCtxSeq:         &claudeSeen,
		LinesBeforeThisTurn: &linesBefore,
	})

	wantPath := filepath.ToSlash(filepath.Join(rootDir, ".mindfs", "sessions", created.Key+".blocks.jsonl"))
	if !strings.Contains(got, wantPath) {
		t.Fatalf("switch hint does not point at the block stream %q: %q", wantPath, got)
	}
	if !strings.Contains(got, "last 3 lines") {
		t.Fatalf("switch hint does not ask for the unseen block lines: %q", got)
	}
}

// 迁移提示必须是「可选线索」，不能要求 agent 读不到就停下。
//
// 现场（2026-11-19 fn / CMAI / codex）：会话压缩后，历史里残留的旧提示仍带着一个
// 已失效的绝对路径；文案末句「Only if reading fails, output a brief error and stop」
// 让 agent 原地停下，整轮报废。提示要列出多个候选位置，并在一个都读不到时明确让
// agent 去读自己的会话记录或直接用现有上下文继续。
func TestPrependSwitchHintIsLenientAndListsCandidates(t *testing.T) {
	rootDir := t.TempDir()
	manager := session.NewManager(rootfs.NewRootInfo("mindfs", "mindfs", rootDir))
	created, err := manager.Create(context.Background(), session.CreateInput{
		Type: session.TypeChat,
		Name: "Task",
	})
	if err != nil {
		t.Fatalf("Create session: %v", err)
	}
	if err := manager.AppendBlocks(context.Background(), created.Key, []session.Block{
		{Seq: 1, Pos: 0, Type: session.BlockTypeText, Text: "seen"},
		{Seq: 2, Pos: 0, Type: session.BlockTypeText, Text: "unseen"},
	}); err != nil {
		t.Fatalf("AppendBlocks: %v", err)
	}

	service := &Service{}
	codexSeen := 1
	linesBefore := 2
	got := service.BuildPrompt(BuildPromptInput{
		Session:             created,
		Manager:             manager,
		Agent:               "codex",
		Message:             "继续",
		AgentCtxSeq:         &codexSeen,
		LinesBeforeThisTurn: &linesBefore,
	})

	blocksPath := filepath.ToSlash(filepath.Join(rootDir, ".mindfs", "sessions", created.Key+".blocks.jsonl"))
	logPath := filepath.ToSlash(filepath.Join(rootDir, ".mindfs", "sessions", created.Key+".jsonl"))
	for _, want := range []string{blocksPath, logPath, "~/.codex/sessions", "~/.claude/projects"} {
		if !strings.Contains(got, want) {
			t.Fatalf("lenient hint missing %q: %q", want, got)
		}
	}
	for _, banned := range []string{"output a brief error and stop", "do not send any natural-language response"} {
		if strings.Contains(got, banned) {
			t.Fatalf("hint still contains the blocking instruction %q: %q", banned, got)
		}
	}
}

// 一个 MindFS 侧文件都读不到时，仍然给出宽松提示：不要停下，去读自己的会话记录
// 或用现有上下文继续（而不是像旧文案那样让 agent 报错停摆）。
func TestPrependSwitchHintLenientWhenAllFilesMissing(t *testing.T) {
	rootDir := t.TempDir()
	manager := session.NewManager(rootfs.NewRootInfo("mindfs", "mindfs", rootDir))
	created, err := manager.Create(context.Background(), session.CreateInput{
		Type: session.TypeChat,
		Name: "Task",
	})
	if err != nil {
		t.Fatalf("Create session: %v", err)
	}
	for _, path := range []string{
		manager.ExchangeLogAbsolutePath(created.Key),
		manager.BlocksLogAbsolutePath(created.Key),
	} {
		_ = os.Remove(path)
	}

	service := &Service{}
	codexSeen := 1
	linesBefore := 4
	got := service.BuildPrompt(BuildPromptInput{
		Session:             created,
		Manager:             manager,
		Agent:               "codex",
		Message:             "hi",
		AgentCtxSeq:         &codexSeen,
		LinesBeforeThisTurn: &linesBefore,
	})
	if !strings.Contains(got, "~/.codex/sessions") {
		t.Fatalf("hint does not point at the agent's own session records: %q", got)
	}
	if strings.Contains(got, manager.ExchangeLogAbsolutePath(created.Key)) {
		t.Fatalf("hint still lists a file that does not exist: %q", got)
	}
	if strings.Contains(got, "output a brief error and stop") {
		t.Fatalf("hint tells the agent to stop when files are missing: %q", got)
	}
	if !strings.Contains(got, "hi") {
		t.Fatalf("user message lost: %q", got)
	}
}
