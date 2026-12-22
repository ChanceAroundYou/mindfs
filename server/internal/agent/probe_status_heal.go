package agent

import (
	"context"
	"log"
	"strings"
	"time"
)

// emptyModelsReprobeCooldown 限制同一 agent 的模型补探频率。
const emptyModelsReprobeCooldown = 5 * time.Minute

// RefreshModelsIfEmpty 补探「可用但模型表为空」的 agent。
//
// 模型表是探测时从 agent 进程取的一次性快照：agy 的目录来自进程启动时对
// loadCodeAssist 的拉取，网络抖动会让它只返回空列表且不报错，探测结果随后
// 一直缓存到进程重启。这里按冷却时间重探一次；成功后 setStatus 通过监听器
// 推送 agent.status.changed，界面无需刷新即可拿到模型。
func (p *Prober) RefreshModelsIfEmpty(name string) bool {
	if p == nil {
		return false
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return false
	}

	p.mu.Lock()
	status, ok := p.statuses[name]
	if !ok || !status.Available || len(status.Models) > 0 {
		p.mu.Unlock()
		return false
	}
	now := time.Now()
	if p.modelRetryAt == nil {
		p.modelRetryAt = make(map[string]time.Time)
	}
	if last, seen := p.modelRetryAt[name]; seen && now.Sub(last) < emptyModelsReprobeCooldown {
		p.mu.Unlock()
		return false
	}
	p.modelRetryAt[name] = now
	reprobe := p.reprobe
	p.mu.Unlock()

	log.Printf("[agent/probe] model_refresh.schedule agent=%s reason=empty_models", name)
	if reprobe != nil {
		reprobe(name)
		return true
	}
	// 不能复用 HTTP 请求的 ctx：handler 返回后它会被取消。
	go p.ProbeOne(context.Background(), name)
	return true
}
