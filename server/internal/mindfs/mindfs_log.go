package mindfs

import (
	"log"
	"os"
	"strings"
)

// mindfs 日志降噪开关（Plan 2026-12-19 §11.4）。
//
// 常规运行期会重复触发的信息性日志（卡住事件回收、重试簿记、配额释放、
// 看门狗汇总等）改走 mindfsLogDebugf：默认静默，设 MINDFS_WORKFLOW_DEBUG=1
// 后输出，排查时不必改代码。错误、状态变化、证据与关键副作用日志不受
// 开关影响，仍然无条件输出；不得把错误日志整体改走本开关。
var mindfsLogDebug = mindfsDebugFromEnv()

func mindfsDebugFromEnv() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("MINDFS_WORKFLOW_DEBUG"))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// mindfsLogDebugf 只在详细诊断开启时输出，格式与 log.Printf 相同。
func mindfsLogDebugf(format string, args ...any) {
	if mindfsLogDebug {
		log.Printf(format, args...)
	}
}
