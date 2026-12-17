package kanban

import (
	"context"
	"strings"
	"time"
	"unicode"
)

// worker 原文只留在会话转录里；任务流只展示转述。转述没产出时给结构化兜底，
// 而不是把 Agent 的逐字叙述塞进卡片（那正是 #100 不可读的原因）。
//
// 只用于成功回合：失败回合的结论就是「没跑成」，兜底写进 result_summary 会把
// 系统提示当成任务结论（见 executeDirectActivity 的失败分支）。
const (
	turnSummaryUserLimit   = 100
	turnSummaryReasonLimit = 120
	// relayPendingNotice 同时覆盖「压缩还在路上」与「压缩器从未配置」：不猜进度。
	relayPendingNotice = "本轮已完成；转述摘要尚未生成。原始输出可在会话转录中查看。"
	// relayFailedNotice 是压缩明确失败后的结构化报错。
	relayFailedNotice = "转述摘要生成失败。原始输出可在会话转录中查看。"
)

// relayPendingSummary 生成「转述尚未可用」时的兜底文案。
func relayPendingSummary(ctx context.Context, activities *ActivityStore, taskID string) string {
	return relaySummaryNotice(ctx, activities, taskID, relayPendingNotice)
}

// relayFailedSummary 生成压缩失败后的结构化报错文案。
func relayFailedSummary(ctx context.Context, activities *ActivityStore, taskID string) string {
	return relaySummaryNotice(ctx, activities, taskID, relayFailedNotice)
}

// relaySummaryNotice 只使用任务里已有的数据（固定文案 + 用户诉求），绝不读取
// worker 原文；原文的去处只有会话转录。
func relaySummaryNotice(ctx context.Context, activities *ActivityStore, taskID, notice string) string {
	var b strings.Builder
	b.WriteString(notice)
	if activities != nil {
		if user, err := activities.PrecedingUserMessage(ctx, taskID, time.Now().UTC().Add(time.Hour), ""); err == nil && user != nil {
			if request := firstReadableSentence(user.Body, turnSummaryUserLimit); request != "" {
				b.WriteString("\n· 用户诉求：")
				b.WriteString(request)
			}
		}
	}
	return truncateSummary(b.String())
}

// firstReadableSentence 从一段可能是 Markdown / 工具噪声的文本里取第一句可读
// 内容：跳过空行、代码围栏与纯符号行，折叠空白，再按句末标点截断。
func firstReadableSentence(text string, limit int) string {
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			continue
		}
		line = strings.TrimLeft(line, "#>*-+ \t")
		line = strings.Join(strings.Fields(line), " ")
		if line == "" || isSymbolOnly(line) {
			continue
		}
		return truncateRunes(cutAtSentence(line, limit), limit)
	}
	return ""
}

func isSymbolOnly(line string) bool {
	for _, r := range line {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// cutAtSentence 在 limit 以内尽量停在真正的边界上；找不到就退到最近换行，
// 再退到最近空白，最后才是硬截。
//
// 「真正的边界」有两种（S3）：
//   - 全角标点（。！？；）本身即句末。中文正文不在句末加空格，要求后随空白会让
//     中文一个边界都找不到，整段退化成硬截；
//   - ASCII 标点（.!?;）必须后随空白/换行/结尾。旧实现无条件认它，于是
//     `192.168.1.15:2222`、版本号、带点的文件名全在点号处被切开，线上卡片留下
//     的就是 `192.168.1.15:222` 这种半截地址。
//
// 结构化块（列表项、加粗标签、「没做」「未验证」段）不被切一半：块从下半段
// 起头时整块放弃 —— 「没做或未验」比少一段更误导。
func cutAtSentence(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	floor := limit / 2
	for i := limit - 1; i >= floor; i-- {
		if !isSentenceEnd(runes, i) {
			continue
		}
		cut := i + 1
		if start := structuralLineStart(runes, cut); start > floor && isStructuralBlockStart(runes[start:]) {
			return strings.TrimRight(string(runes[:start]), " \t\n") + "…"
		}
		return string(runes[:cut])
	}
	for i := limit - 1; i >= floor; i-- {
		if runes[i] == '\n' {
			return strings.TrimRight(string(runes[:i]), " \t") + "…"
		}
	}
	for i := limit - 1; i >= floor; i-- {
		if unicode.IsSpace(runes[i]) {
			return strings.TrimRight(string(runes[:i]), " \t") + "…"
		}
	}
	return string(runes[:limit]) + "…"
}

// isSentenceEnd 判断 runes[i] 能否作为句末。全角标点直接算；ASCII 标点要求
// 后随空白、换行或结尾，否则只是地址/版本号/文件名里的分隔符。
func isSentenceEnd(runes []rune, i int) bool {
	switch runes[i] {
	case '。', '！', '？', '；':
		return true
	case '.', '!', '?', ';':
		return i+1 >= len(runes) || unicode.IsSpace(runes[i+1])
	}
	return false
}

// structuralLineStart 返回 cut 所在行的行首（不跳过缩进，缩进也是行内容的一部分）。
func structuralLineStart(runes []rune, cut int) int {
	start := cut
	for start > 0 && runes[start-1] != '\n' {
		start--
	}
	return start
}

// isStructuralBlockStart 判断一行（已到行首）是不是结构化块：列表项、加粗标签，
// 或「没做」「未验证」这两种固定段。
func isStructuralBlockStart(runes []rune) bool {
	for len(runes) > 0 && (runes[0] == ' ' || runes[0] == '\t') {
		runes = runes[1:]
	}
	if len(runes) == 0 {
		return false
	}
	if runes[0] == '-' || runes[0] == '*' {
		return true
	}
	line := string(runes)
	return strings.HasPrefix(line, "没做") || strings.HasPrefix(line, "未验证")
}

func truncateRunes(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "…"
}
