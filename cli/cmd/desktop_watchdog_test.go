package main

import (
	"testing"
	"time"
)

func stepTicks(t *testing.T, ticks chan<- time.Time) {
	t.Helper()
	select {
	case ticks <- time.Now():
	case <-time.After(time.Second):
		t.Fatal("watchdog 没有在等待 tick，测试驱动超时")
	}
}

func TestWatchWebViewTicksIgnoresHealthyProcess(t *testing.T) {
	ticks := make(chan time.Time, 1)
	dead := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		watchWebViewTicks(func() bool { return true }, ticks, 0, 3,
			func() bool { return false }, func() { dead <- struct{}{} })
		close(done)
	}()
	for i := 0; i < 6; i++ {
		stepTicks(t, ticks)
	}
	close(ticks)
	<-done
	select {
	case <-dead:
		t.Fatal("浏览器进程一直在时不应触发重建")
	default:
	}
}

func TestWatchWebViewTicksRebuildsAfterConsecutiveMisses(t *testing.T) {
	ticks := make(chan time.Time, 1)
	dead := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		watchWebViewTicks(func() bool { return false }, ticks, 0, 3,
			func() bool { return false }, func() { dead <- struct{}{} })
		close(done)
	}()
	stepTicks(t, ticks)
	stepTicks(t, ticks)
	select {
	case <-dead:
		t.Fatal("不足 missLimit 次就触发了重建")
	default:
	}
	stepTicks(t, ticks)
	select {
	case <-dead:
	case <-time.After(time.Second):
		t.Fatal("达到 missLimit 次后没有触发重建")
	}
	<-done
}

func TestWatchWebViewTicksResetsOnSingleHit(t *testing.T) {
	ticks := make(chan time.Time, 1)
	dead := make(chan struct{}, 1)
	done := make(chan struct{})
	results := []bool{false, false, true, false, false}
	i := 0
	go func() {
		watchWebViewTicks(func() bool {
			r := results[i]
			i++
			return r
		}, ticks, 0, 3, func() bool { return false }, func() { dead <- struct{}{} })
		close(done)
	}()
	for range results {
		stepTicks(t, ticks)
	}
	select {
	case <-dead:
		t.Fatal("中途探测成功过，连续计数应被重置")
	default:
	}
	close(ticks)
	<-done
}

func TestWatchWebViewTicksWarmupGraceCountsUnseenProcess(t *testing.T) {
	ticks := make(chan time.Time, 1)
	dead := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		watchWebViewTicks(func() bool { return false }, ticks, 2, 1,
			func() bool { return false }, func() { dead <- struct{}{} })
		close(done)
	}()
	for i := 0; i < 2; i++ {
		stepTicks(t, ticks)
		select {
		case <-dead:
			t.Fatal("宽限期内不应触发重建")
		default:
		}
	}
	stepTicks(t, ticks)
	select {
	case <-dead:
	case <-time.After(time.Second):
		t.Fatal("宽限期结束后首次探测失败应触发重建")
	}
	<-done
}

func TestWatchWebViewTicksStopsWithoutRebuild(t *testing.T) {
	ticks := make(chan time.Time, 1)
	dead := make(chan struct{}, 1)
	done := make(chan struct{})
	stopped := false
	go func() {
		watchWebViewTicks(func() bool { return false }, ticks, 0, 1,
			func() bool { return stopped }, func() { dead <- struct{}{} })
		close(done)
	}()
	stopped = true
	stepTicks(t, ticks)
	<-done
	select {
	case <-dead:
		t.Fatal("已停止的看门狗不应触发重建")
	default:
	}
}
