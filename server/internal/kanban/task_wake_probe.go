package kanban

import (
	"context"
	"strings"
	"time"
)

// TaskWakeLiveTool 是停滞检测专用的「当前回合在飞长工具」窄快照。
// 只携带身份与归属，绝不含工具入参/正文：探针不读转录文本、不读 Meta["input"]。
type TaskWakeLiveTool struct {
	RootID     string
	SessionKey string
	TurnID     string
	CallID     string
	Kind       string
	Title      string
}

// TaskWakeLiveToolReader 是独立于 RouterToolCallReplayReader 的只读活探针端口。
//
// 背景：生产 ReadCompletedToolCalls 只回 status=complete 的块，taskWakeToolSignature
// 里的 running 分支在真实适配器上永远拿不到信号（只有测试假 reader 注入 running）。
// 本端口从 StreamHub 当前活回合 + 当前执行中的命令 ID 恢复「明确仍在运行」这一信号。
//
// 失败关闭：found=false 表示当前没有可信的在飞长工具，包括回合已结束、会话换绑、或
// StreamHub 重启后内存活态丢失；调用方不得据此豁免，也不回退磁盘上可能 stale 的
// running（GetFullToolCall 的磁盘回退在重启后会把已死工具读成 running）。
//
// 仅当前 hub 回合、当前会话、且工具块显式 running 才 found=true。历史回合残留、已完成
// （含反复读文件）、旧绑定与重启前孤儿 running 一律 found=false；静默心跳/活跃位本身
// 不产生 running 工具，因此不能续期。
type TaskWakeLiveToolReader interface {
	ReadRunningToolCall(ctx context.Context, rootID, sessionKey string, now time.Time) (tool TaskWakeLiveTool, found bool, err error)
}

// taskWakeLiveToolReader 在已注入的 replay reader 上做可选接口断言。
// 不新增 Service 字段/setter：生产装配把 routerTranscriptReader（同时实现两个读口）
// 经 SetRouterToolCallReplayReader 注入；旧的/测试假 reader 不实现本端口时 ok=false，
// 长工具豁免回退到既有 runningTool/complete 签名路径，行为不变。
func (s *Service) taskWakeLiveToolReader() (TaskWakeLiveToolReader, bool) {
	reader := s.routerToolCallReplayReader()
	if reader == nil {
		return nil, false
	}
	live, ok := reader.(TaskWakeLiveToolReader)
	return live, ok
}

// taskWakeLiveRunning 报告当前候选会话是否有属于当前活回合的在飞长工具可豁免。
// 任何不确定（空会话、未装配探针、reader 不实现端口、读取错误、found=false、身份缺失）
// 都失败关闭为 false，绝不因探针异常阻塞或误豁免停滞判定。now 是本次观察时刻，透传给
// 适配器；活态/回合闸门是事件与身份驱动的——hub 刻意不做静默超时（真在跑的长工具会长
// 时间无事件，按静默判结束是错的），所以 now 不用于把长工具按静默时长误判为结束。
func (s *Service) taskWakeLiveRunning(ctx context.Context, rootID, sessionKey string, now time.Time) bool {
	if strings.TrimSpace(sessionKey) == "" {
		return false
	}
	live, ok := s.taskWakeLiveToolReader()
	if !ok {
		return false
	}
	tool, found, err := live.ReadRunningToolCall(ctx, rootID, sessionKey, now)
	if err != nil {
		return false
	}
	return tool.RootID == rootID && tool.SessionKey == sessionKey && tool.Kind == "execute" && taskWakeLiveToolCurrent(tool, found)
}

// taskWakeLiveToolCurrent 是探针结果进入豁免前的纯收口：必须确实找到在飞工具，且
// 回合/调用身份齐全。root/session/回合归属、旧回合/换绑/重启的失败关闭由适配器与
// StreamHub 闸门保证；这里再挡掉空身份这种不可信结果。工具块不带开始时间，因此不做
// 按年龄截断——一个仍在当前回合真实运行的长工具应持续豁免到它完成或失联；反复读文件
// 与心跳根本不产生 running 块，也就无从续期。
func taskWakeLiveToolCurrent(tool TaskWakeLiveTool, found bool) bool {
	if !found {
		return false
	}
	return strings.TrimSpace(tool.TurnID) != "" && strings.TrimSpace(tool.CallID) != ""
}
