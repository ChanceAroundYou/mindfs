package kanban

import (
	"log"
	"os"
	"strings"
)

// kanban 日志降噪开关（Plan 2026-12-19 §11.4）。
//
// 常规运行期会重复触发的信息性日志（卡住事件回收、重试簿记、配额释放、
// 看门狗汇总等）改走 kanbanLogDebugf：默认静默，设 MINDFS_KANBAN_DEBUG=1
// 后输出，排查时不必改代码。错误、状态变化、证据与关键副作用日志不受
// 开关影响，仍然无条件输出；不得把错误日志整体改走本开关。
var kanbanLogDebug = kanbanDebugFromEnv()

func kanbanDebugFromEnv() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("MINDFS_KANBAN_DEBUG"))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// kanbanLogDebugf 只在详细诊断开启时输出，格式与 log.Printf 相同。
func kanbanLogDebugf(format string, args ...any) {
	if kanbanLogDebug {
		log.Printf(format, args...)
	}
}