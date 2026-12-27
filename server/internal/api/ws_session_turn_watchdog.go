package api

import (
	"context"
	"log"
	"time"
)

// 回合空闲看门狗。
//
// ACP 的 `session/prompt` 没有死线，SDK 只在 ctx 被取消时才向 agent 发 cancel。
// agent 一旦卡住（后台任务、网络、内部死锁），`SendMessage` 永不返回，`pending`
// 与前端「运行中」就一直亮着 —— 实测 2026-11-25 `/compact` 那一轮 19:49:07 发出、
// 20:00:08 才有落盘，这 11 分钟里没有任何更新，用户看到的就是「已完成却仍在运行」。
//
// 判据用「连续多久没有任何 OnUpdate」：比单条命令的工具超时（Hermes 420s）宽得多，
// 正常的长工具不会触发；真正的卡死则以小时计。
const (
	sessionTurnIdleTimeout = 30 * time.Minute
	sessionTurnIdlePoll    = 30 * time.Second
)

// watchSessionTurnIdle 在回合期间轮询空闲时长，超阈值就取消回合 ctx。
// done 关闭（正常收尾）或 ctx 结束即退出。
//
// stillWaiting 是「仍在正常等用户回答」的权威读数（生产传 StreamHub.AwaitingAnswer）。
// 只有 tracker 置位**且** stillWaiting() 为真才豁免空闲计时：答已提交（hub 已清 awaiting）
// 但 tool terminal 丢失时不再无限豁免，超时即走既有取消收口 —— 故障收敛不被无限阻塞。
// stillWaiting 为 nil 时退回只看 tracker（保持测试/兼容调用方行为）。
func watchSessionTurnIdle(
	ctx context.Context,
	cancel context.CancelFunc,
	tracker *turnUpdateTracker,
	timeout time.Duration,
	poll time.Duration,
	rootID, key, requestID string,
	done <-chan struct{},
	stillWaiting func() bool,
	scheduledWait ...func() bool,
) {
	if timeout <= 0 {
		timeout = sessionTurnIdleTimeout
	}
	if poll <= 0 {
		poll = sessionTurnIdlePoll
	}
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
			// ask_user 停在等用户回答时，长时间没有事件流是预期行为，不是僵死。
			// 这里原先会照常取消回合，把仍可作答的提问卡关掉（2026-11-30）。
			// 但「等用户回答」必须以 hub 的 awaiting 为准：用户已提交答案（hub 已清）后
			// tracker 仍停留在 waiting（tool terminal 丢失）时不得无限豁免。
			if tracker.WaitingForUser() && (stillWaiting == nil || stillWaiting()) {
				continue
			}
			if len(scheduledWait) > 0 && scheduledWait[0] != nil && scheduledWait[0]() {
				continue
			}
			idle := tracker.IdleFor()
			if idle < timeout {
				continue
			}
			log.Printf("[ws] session.turn.idle_timeout root=%s session=%s request=%s idle=%s timeout=%s —— 回合连续无更新，取消本轮",
				rootID, key, requestID, idle.Round(time.Second), timeout)
			cancel()
			return
		}
	}
}
