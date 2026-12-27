package usecase

import (
	"context"
	"strings"
	"testing"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

// 回合收尾之后的续跑追加（2026-11-25 用户报「工具调用堆在正文后面」）。
//
// 行为判据：首轮落盘的块位置不动，迟到的事件按到达顺序接在后面；已经落过盘的
// 工具卡状态变化在原 pos 上补正，不新开卡。

func newTailTestSession(t *testing.T) (*session.Manager, string) {
	t.Helper()
	root := fs.NewRootInfo("root", "Root", t.TempDir())
	manager := session.NewManager(root)
	created, err := manager.Create(context.Background(), session.CreateInput{
		Type: session.TypeChat, Agent: "hermes", Name: "Tail",
	})
	if err != nil {
		t.Fatal(err)
	}
	return manager, created.Key
}

func tailTestTool(callID, status string) *agenttypes.ToolCall {
	return &agenttypes.ToolCall{CallID: callID, Kind: "execute", Status: status, Title: callID}
}

// 首轮落盘 [正文, 工具 c1]，之后到达「一段续跑正文 + 工具 c2」。
func TestTurnTailAppendsContinuationAfterInitialBlocks(t *testing.T) {
	manager, key := newTailTestSession(t)
	state := &turnStreamState{}
	state.mu.Lock()
	state.content = "先想后做"
	state.mu.Unlock()
	state.addAux(session.ExchangeAux{Line: state.assistantLine(), ToolCall: tailTestTool("c1", "running")})

	content, rawAux := state.snapshot()
	initial, err := persistTurnBlocksReturning(context.Background(), manager, key, 2, "turn-1", content, dedupeExchangeAuxBuffer(rawAux))
	if err != nil {
		t.Fatal(err)
	}
	if len(initial) != 2 {
		t.Fatalf("首轮块数 = %d, want 2", len(initial))
	}
	w := newTurnTailWriter(manager, key, 2, "turn-1", state, len(content), len(rawAux), initial)

	// 续跑：先一句话，再一个工具（与真实顺序一致：文本块先到，工具卡在它之后）。
	state.appendChunk("续跑正文")
	state.addAux(session.ExchangeAux{Line: state.assistantLine(), ToolCall: tailTestTool("c2", "running")})
	w.flush(true)

	resolved, err := manager.ReadResolvedBlocks(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	if len(resolved) != 4 {
		t.Fatalf("块数 = %d, want 4: %+v", len(resolved), resolved)
	}
	for i, block := range resolved {
		if block.Pos != i {
			t.Fatalf("pos[%d] = %d，续跑没有顺延在首轮之后: %+v", i, block.Pos, resolved)
		}
	}
	if resolved[0].Type != session.BlockTypeText || resolved[0].Text != "先想后做" {
		t.Fatalf("首轮正文被改写: %+v", resolved[0])
	}
	if resolved[1].ToolCall == nil || resolved[1].ToolCall.CallID != "c1" {
		t.Fatalf("首轮工具卡被挪动: %+v", resolved[1])
	}
	if resolved[2].Type != session.BlockTypeText || strings.TrimSpace(resolved[2].Text) != "续跑正文" {
		t.Fatalf("迟到的正文没有接在首轮之后: %+v", resolved[2])
	}
	if resolved[3].ToolCall == nil || resolved[3].ToolCall.CallID != "c2" {
		t.Fatalf("迟到的工具卡没有接在正文之后: %+v", resolved[3])
	}
}

// 已落盘工具卡的完成状态：在原 pos 上 revision+1，不新开卡。
func TestTurnTailRevisesPersistedToolStatusInPlace(t *testing.T) {
	manager, key := newTailTestSession(t)
	state := &turnStreamState{}
	state.mu.Lock()
	state.content = "正文"
	state.mu.Unlock()
	state.addAux(session.ExchangeAux{Line: state.assistantLine(), ToolCall: tailTestTool("c1", "running")})

	content, rawAux := state.snapshot()
	initial, err := persistTurnBlocksReturning(context.Background(), manager, key, 2, "turn-1", content, dedupeExchangeAuxBuffer(rawAux))
	if err != nil {
		t.Fatal(err)
	}
	w := newTurnTailWriter(manager, key, 2, "turn-1", state, len(content), len(rawAux), initial)

	state.addAux(session.ExchangeAux{Line: state.assistantLine(), ToolCall: tailTestTool("c1", "completed")})
	w.flush(true)

	resolved, err := manager.ReadResolvedBlocks(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	toolBlocks := 0
	var tool session.Block
	for _, block := range resolved {
		if block.Type == session.BlockTypeToolCall {
			toolBlocks++
			tool = block
		}
	}
	if toolBlocks != 1 {
		t.Fatalf("同一 callId 落出 %d 张卡，want 1: %+v", toolBlocks, resolved)
	}
	if tool.ToolCall == nil || tool.ToolCall.Status != "completed" {
		t.Fatalf("工具状态没有补正: %+v", tool.ToolCall)
	}
	if tool.Revision != 1 {
		t.Fatalf("revision = %d, want 1（补正必须走 revision+1）", tool.Revision)
	}
	if tool.Pos != 1 {
		t.Fatalf("pos = %d, want 1（不得换位置）", tool.Pos)
	}
}

// 行号平移：已落盘前缀的最后一行写没写完，决定续跑里 aux 的相对行号。
func TestTurnTailPrefixLines(t *testing.T) {
	cases := []struct {
		prefix string
		want   int
	}{
		{"", 0},
		{"aaa", 0},   // 最后一行还没写完，剩余部分属于增量
		{"aaa\n", 1}, // 行已收口
		{"aaa\n\n", 1},
		{"a\nb", 1},
		{"a\nb\n", 2},
	}
	for _, tc := range cases {
		if got := turnTailPrefixLines(tc.prefix); got != tc.want {
			t.Fatalf("turnTailPrefixLines(%q) = %d, want %d", tc.prefix, got, tc.want)
		}
	}
}

// 只有空白增量时不落空块，游标仍然推进（否则同一段空白会被反复编译）。
func TestTurnTailSkipsBlankDelta(t *testing.T) {
	manager, key := newTailTestSession(t)
	state := &turnStreamState{}
	state.mu.Lock()
	state.content = "正文"
	state.mu.Unlock()
	content, rawAux := state.snapshot()
	initial, err := persistTurnBlocksReturning(context.Background(), manager, key, 2, "turn-1", content, dedupeExchangeAuxBuffer(rawAux))
	if err != nil {
		t.Fatal(err)
	}
	w := newTurnTailWriter(manager, key, 2, "turn-1", state, len(content), len(rawAux), initial)

	state.appendChunk("\n\n")
	w.flush(true)

	resolved, err := manager.ReadResolvedBlocks(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	if len(resolved) != 1 {
		t.Fatalf("空白增量落出了 %d 个块: %+v", len(resolved), resolved)
	}
	if w.contentAt != len("正文\n\n") {
		t.Fatalf("contentAt = %d, want %d：游标必须推进", w.contentAt, len("正文\n\n"))
	}
}

// 完成态事件通常只带 CallID/Status：必须合并回开卡时的标题并沿用原行号，
// 否则普通工具卡在落盘块流里永远停在 running（前端 settleRunningTools 掩盖了这一点）。
func TestAppendToolAuxCarriesTerminalStatusToOriginalCard(t *testing.T) {
	state := &turnStreamState{}
	state.appendChunk("正文\n")
	running := agenttypes.ToolCall{CallID: "c1", Kind: "execute", Status: "running", Title: "Bash"}
	first, ok := state.appendToolAux(running)
	if !ok {
		t.Fatal("running 工具卡应当落盘")
	}
	state.appendChunk("更多正文\n")

	done, ok := state.appendToolAux(agenttypes.ToolCall{CallID: "c1", Status: "completed"})
	if !ok {
		t.Fatal("只有 CallID/Status 的完成事件也应当落盘")
	}
	if done.Line != first.Line {
		t.Fatalf("完成事件行号 = %d，want %d（不能把卡片挪到正文末尾）", done.Line, first.Line)
	}
	if done.ToolCall == nil || done.ToolCall.Title != "Bash" || done.ToolCall.Status != "completed" {
		t.Fatalf("完成事件没有合并回完整工具调用: %+v", done.ToolCall)
	}

	_, rawAux := state.snapshot()
	merged := dedupeExchangeAuxBuffer(rawAux)
	if len(merged) != 1 || merged[0].ToolCall == nil {
		t.Fatalf("同一 callId 去重后应只剩一张卡: %+v", merged)
	}
	if merged[0].Line != first.Line || merged[0].ToolCall.Status != "completed" || merged[0].ToolCall.Title != "Bash" {
		t.Fatalf("去重后不是原位置上的完成态: %+v", merged[0])
	}
}

// 没有开卡事件、自身又没有任何可显示字段的完成事件不落盘，避免凭空多出一张空卡。
func TestAppendToolAuxSkipsBareStatusWithoutCard(t *testing.T) {
	state := &turnStreamState{}
	if _, ok := state.appendToolAux(agenttypes.ToolCall{CallID: "ghost", Status: "completed"}); ok {
		t.Fatal("没有标题/内容的孤立完成事件不应落盘")
	}
}

// 定时落盘只许按字节累积：同一轮正文不能因为中间夹了思考/工具事件就多出空行，
// 否则落盘正文与聊天流（原始 chunk 拼接）是两份不同的文本。
// 同一条测试顺带钉住工具卡终态：running + 只有 CallID/Status 的 completed。
func TestTurnStreamStateKeepsRawTextAndToolTerminalStatus(t *testing.T) {
	state := &turnStreamState{}
	state.appendChunk("第一段")
	state.appendChunk("第二段")
	// thought_chunk / tool_update 事件本身不进 content，只在旧实现里触发空行注入。
	state.appendChunk("、未 push")
	state.appendChunk("、未触碰生产服务。")
	if _, ok := state.appendToolAux(agenttypes.ToolCall{CallID: "c1", Kind: "execute", Status: "running", Title: "Bash"}); !ok {
		t.Fatal("running 工具卡应当落盘")
	}
	state.appendToolAux(agenttypes.ToolCall{CallID: "c1", Status: "completed"})

	content, rawAux := state.snapshot()
	const want = "第一段第二段、未 push、未触碰生产服务。"
	if content != want {
		t.Fatalf("落盘正文 = %q, want %q", content, want)
	}
	blocks := session.BuildTurnBlocks(2, turnBlockStep, "turn-1", content, dedupeExchangeAuxBuffer(rawAux))
	var tool *session.Block
	for i := range blocks {
		if blocks[i].Type == session.BlockTypeToolCall {
			tool = &blocks[i]
		}
	}
	if tool == nil || tool.ToolCall == nil {
		t.Fatalf("块流里没有工具卡: %+v", blocks)
	}
	if tool.ToolCall.Status != "completed" || tool.ToolCall.Title != "Bash" {
		t.Fatalf("工具卡终态/标题 = %q/%q, want completed/Bash", tool.ToolCall.Status, tool.ToolCall.Title)
	}
}

// 工具卡按事件发生时的正文字节数锚定；同一张卡的 update 沿用开卡位置。
func TestTurnStreamStateAnchorsAuxByContentOffset(t *testing.T) {
	state := &turnStreamState{}
	state.appendChunk("先分析")
	opened, ok := state.appendToolAux(agenttypes.ToolCall{CallID: "c1", Kind: "execute", Status: "running", Title: "Bash"})
	if !ok || !opened.OffsetSet || opened.Offset != len("先分析") {
		t.Fatalf("开卡锚点 = %+v, want offset=%d", opened, len("先分析"))
	}
	state.appendChunk("再动手")
	updated, ok := state.appendToolAux(agenttypes.ToolCall{CallID: "c1", Status: "completed"})
	if !ok || !updated.OffsetSet || updated.Offset != len("先分析") {
		t.Fatalf("update 锚点 = %+v, want 沿用 %d", updated, len("先分析"))
	}
}

// 首轮落盘之后的迟到事件：工具事件先于续跑正文到达时，偏移要平移到增量起点，
// 块序必须是 [正文][c1][c2][续跑正文]，不能因为绝对偏移把工具挤到续跑正文后面。
func TestTurnTailKeepsOffsetOrderForLateAux(t *testing.T) {
	manager, key := newTailTestSession(t)
	state := &turnStreamState{}
	state.appendChunk("前文")
	if _, ok := state.appendToolAux(agenttypes.ToolCall{CallID: "c1", Kind: "execute", Status: "running", Title: "Bash"}); !ok {
		t.Fatal("c1 应当落盘")
	}
	content, rawAux := state.snapshot()
	initial, err := persistTurnBlocksReturning(context.Background(), manager, key, 2, "turn-1", content, dedupeExchangeAuxBuffer(rawAux))
	if err != nil {
		t.Fatal(err)
	}
	w := newTurnTailWriter(manager, key, 2, "turn-1", state, len(content), len(rawAux), initial)

	// 工具事件先到，续跑正文后到：相对偏移 0，必须排在增量正文之前。
	if _, ok := state.appendToolAux(agenttypes.ToolCall{CallID: "c2", Kind: "execute", Status: "running", Title: "Bash"}); !ok {
		t.Fatal("c2 应当落盘")
	}
	state.appendChunk("后文")
	w.flush(true)

	resolved, err := manager.ReadResolvedBlocks(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	want := []session.BlockType{session.BlockTypeText, session.BlockTypeToolCall, session.BlockTypeToolCall, session.BlockTypeText}
	if len(resolved) != len(want) {
		t.Fatalf("块数 = %d, want %d: %+v", len(resolved), len(want), resolved)
	}
	for i, wantType := range want {
		if resolved[i].Type != wantType {
			t.Fatalf("resolved[%d].Type = %s, want %s: %+v", i, resolved[i].Type, wantType, resolved)
		}
		if resolved[i].Pos != i {
			t.Fatalf("pos[%d] = %d", i, resolved[i].Pos)
		}
	}
	if resolved[0].Text != "前文" || resolved[3].Text != "后文" {
		t.Fatalf("正文段 = %q / %q", resolved[0].Text, resolved[3].Text)
	}
}

func TestContinuationPublishesOnlyCommittedBlocks(t *testing.T) {
	m, key := newTailTestSession(t)
	before, err := m.GetMeta(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	state := &turnStreamState{}
	w := newTurnTailWriter(m, key, 850, "turn", state, 0, 0, nil)
	n := 0
	w.onCommit = func(seq int, turn string, at time.Time) {
		n++
		meta, err := m.GetMeta(t.Context(), key)
		if err != nil || !meta.UpdatedAt.Equal(at) || !at.After(before.UpdatedAt) || seq != 850 || turn != "turn" {
			t.Fatalf("bad metadata: %v %v %s %d", meta, err, turn, seq)
		}
		blocks, err := m.ReadResolvedBlocks(t.Context(), key)
		if err != nil || len(blocks) != 1 || blocks[0].Pos != 0 || blocks[0].Revision != n-1 {
			t.Fatalf("blocks: %+v %v", blocks, err)
		}
	}
	for _, status := range []string{"running", "completed"} {
		state.addAux(session.ExchangeAux{ToolCall: tailTestTool("tool", status)})
		w.flush(true)
		w.flush(true)
	}
	if n != 2 {
		t.Fatalf("got %d notices", n)
	}
}

func TestContinuationFlushesFinalFragmentAfterIdle(t *testing.T) {
	manager, key := newTailTestSession(t)
	state := &turnStreamState{}
	w := newTurnTailWriter(manager, key, 850, "turn", state, 0, 0, nil)
	w.lastFlush = time.Now().Add(-2 * turnTailFlushInterval)
	committed := make(chan int, 1)
	w.onCommit = func(seq int, _ string, _ time.Time) { committed <- seq }
	state.appendChunk("last fragment")
	w.note()
	select {
	case <-committed:
		blocks, err := manager.ReadResolvedBlocks(t.Context(), key)
		if err != nil || len(blocks) != 1 || blocks[0].Text != "last fragment" {
			t.Fatalf("blocks: %+v %v", blocks, err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("final fragment never committed")
	}
}
