package kanban

import (
	"context"
	"time"
)

// 会话水位定时兜底（Plan 2026-12-08 批次 4）。
//
// 帧路径的 30s/20 帧节流只在帧到达时求值：工具调用间隙没有帧，内存水位比库内
// 副本新，却没有人把它补写。这里每 30s 扫一次，只补差额，不改判定。

// StartTurnWatermarkFlusher 起一个 30s 的低频兜底扫描。ctx 取消即退出；同一
// Service 重复调用只起一个 goroutine。
func (s *Service) StartTurnWatermarkFlusher(ctx context.Context) {
	if s == nil {
		return
	}
	s.turnWatermarkFlushOnce.Do(func() {
		go func() {
			ticker := time.NewTicker(turnWatermarkFlushInterval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case now := <-ticker.C:
					s.FlushQuietSessionTurnWatermarks(ctx, now.UTC())
				}
			}
		}()
	})
}
