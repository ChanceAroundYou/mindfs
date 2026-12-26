package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"log"
	"os"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"mindfs/server/app"
)

// 只读本次启动选定的 profile。每进程一个观察者，账户、项目和回合共享同一份快照。
// 不走 boot 解析链，避免触发 pending profile 的确认或回滚。
func watchRouterTuning(ctx context.Context, path string, explicit map[string]bool, boot app.RouterTuning, interval time.Duration) func() (app.RouterTuning, bool) {
	if path == "" {
		return nil
	}
	var current atomic.Pointer[app.RouterTuning]
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		var last [sha256.Size]byte
		var unavailable bool
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			data, err := os.ReadFile(path)
			if err != nil {
				if !unavailable && (!os.IsNotExist(err) || current.Load() != nil) {
					log.Print("[router] config unavailable, retaining previous tuning")
				}
				unavailable = true
				continue
			}
			unavailable = false
			sum := sha256.Sum256(data)
			if sum == last {
				continue
			}
			last = sum
			next, ok := decodeRouterTuning(data, explicit, boot)
			if !ok {
				log.Print("[router] missing or invalid router section, retaining previous tuning")
				continue
			}
			if prev := current.Swap(&next); (prev != nil && *prev != next) || (prev == nil && boot != next) {
				log.Print("[router] updated turn settings for subsequent turns")
			}
		}
	}()
	return func() (app.RouterTuning, bool) {
		if v := current.Load(); v != nil {
			return *v, true
		}
		return app.RouterTuning{}, false
	}
}

func decodeRouterTuning(data []byte, explicit map[string]bool, boot app.RouterTuning) (app.RouterTuning, bool) {
	var cfg startupConfig
	if json.Unmarshal(data, &cfg) != nil || cfg.Router == nil {
		return boot, false
	}
	// 缺省字段沿用启动时的默认语义。只有明确传入的 flag 持续覆盖文件。
	var v app.RouterTuning
	if explicit["router-agent"] {
		v.Agent = boot.Agent
	}
	if explicit["router-model"] {
		v.Model = boot.Model
	}
	if explicit["router-effort"] {
		v.Effort = boot.Effort
	}
	if explicit["router-turn-timeout"] {
		v.TurnTimeout = boot.TurnTimeout
	}
	if explicit["router-idle-close"] {
		v.IdleClose = boot.IdleClose
	}
	err := applyStartupConfig(startupConfig{Router: cfg.Router}, explicit, startupFlags{
		TaskRouterSelection: &v.Task,
		RouterAgent:         &v.Agent, RouterModel: &v.Model, RouterEffort: &v.Effort,
		RouterTurnTimeout: &v.TurnTimeout, RouterIdleClose: &v.IdleClose,
	})
	if err != nil || v.TurnTimeout < 0 || v.IdleClose < 0 {
		return boot, false
	}
	for _, value := range []string{v.Agent, v.Model, v.Effort} {
		if strings.IndexFunc(value, unicode.IsControl) >= 0 {
			return boot, false
		}
	}
	return v, true
}
