package api

import "unicode/utf8"

// turnExcerptMaxBytes 给结算摘录的内存占用封顶；它远高于 Router 事件载荷与 brief
// 的上限，正常情况下最后一段助手回复会完整保留到这里。
const turnExcerptMaxBytes = 48 * 1024

// appendTurnExcerpt 累积当前文本段；超内存上限时按 UTF-8 边界截掉尾部。
func appendTurnExcerpt(current, chunk string) string {
	if len(current) >= turnExcerptMaxBytes {
		return current
	}
	combined := current + chunk
	if len(combined) <= turnExcerptMaxBytes {
		return combined
	}
	end := turnExcerptMaxBytes
	for end > 0 && !utf8.RuneStart(combined[end]) {
		end--
	}
	return combined[:end]
}
