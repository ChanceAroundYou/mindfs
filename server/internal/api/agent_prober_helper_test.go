package api

import (
	"time"

	"mindfs/server/internal/agent"
)

// testProberWithAgents 造一个「这些 Agent 都可用」的探针。ReportSuccess 是
// 生产链路里真实存在的入口（运行时成功会标可用），不额外开测试专用写口。
//
// 原先定义在 appcontext_activity_test.go（随直连执行器删除）；多个存活的
// 会话/广播测试仍用它，迁到这里。
func testProberWithAgents(names ...string) *agent.Prober {
	prober := agent.NewProber(nil, nil, time.Minute)
	for _, name := range names {
		prober.ReportSuccess(name)
	}
	return prober
}
