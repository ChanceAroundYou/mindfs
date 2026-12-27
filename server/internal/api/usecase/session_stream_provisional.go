package usecase

import (
	"context"
	"log"

	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/session"
)

type provisionalTool struct {
	pos      int
	answered bool
}

type provisionalText struct {
	pos, start, end, revision int
	text                      string
}

// provisionalStreamWriter 把流式正文/工具卡追加成未封口块。写失败只记日志：
// 它守的是「崩溃后能补回」，绝不能因为磁盘问题打断正在进行的模型回合。
type provisionalStreamWriter struct {
	manager *session.Manager
	key     string
	seq     int
	turnID  string
	pos     int
	tools   map[string]provisionalTool
	texts   []provisionalText
	textLen int
}

func newProvisionalStreamWriter(manager *session.Manager, key string, userSeq int, turnID string) *provisionalStreamWriter {
	if manager == nil || userSeq <= 0 || turnID == "" {
		return nil
	}
	return &provisionalStreamWriter{manager: manager, key: key, seq: userSeq + 1, turnID: turnID, tools: map[string]provisionalTool{}}
}

func (w *provisionalStreamWriter) nextPos() int {
	pos := w.pos
	w.pos++
	return pos
}

func (w *provisionalStreamWriter) text(content string) {
	if w == nil || content == "" {
		return
	}
	pos := w.nextPos()
	w.texts = append(w.texts, provisionalText{pos: pos, start: w.textLen, end: w.textLen + len(content), text: content})
	w.textLen += len(content)
	if err := w.manager.AppendProvisionalText(context.Background(), w.key, w.seq, w.turnID, pos, content); err != nil {
		log.Printf("[session/provisional] text.error session=%s turn=%s err=%v", w.key, w.turnID, err)
	}
}

func (w *provisionalStreamWriter) correct(content string, remap func(int) int) {
	if w == nil {
		return
	}
	for i := range w.texts {
		p := &w.texts[i]
		start, end := remap(p.start), remap(p.end)
		next := content[start:end]
		if next != p.text {
			p.revision++
			if err := w.manager.ReviseProvisionalText(context.Background(), w.key, w.seq, w.turnID, p.pos, p.revision, next); err != nil {
				log.Printf("[session/provisional] correction.error session=%s turn=%s err=%v", w.key, w.turnID, err)
			}
		}
		p.start, p.end, p.text = start, end, next
	}
	w.textLen = len(content)
}

func (w *provisionalStreamWriter) toolCall(call agenttypes.ToolCall) {
	if w == nil || call.CallID == "" {
		return
	}
	// 普通工具只留开卡。提问的答案可能早于回合结束很久，须在原位置再写一次。
	tool, seen := w.tools[call.CallID]
	if seen && (tool.answered || !call.IsAnsweredAsk()) {
		return
	}
	if !seen {
		tool.pos = w.nextPos()
	}
	if err := w.manager.AppendProvisionalToolCall(context.Background(), w.key, w.seq, w.turnID, tool.pos, call); err != nil {
		log.Printf("[session/provisional] tool_call.error session=%s turn=%s call=%s err=%v", w.key, w.turnID, call.CallID, err)
		return
	}
	tool.answered = call.IsAnsweredAsk()
	w.tools[call.CallID] = tool
}
