package main

import (
	"os"
	"testing"

	"mindfs/internal/sessionipc"
)

// 受管会话里运行 go test 时，进程会继承真实会话通道。它优先于测试注入的
// 服务地址，导致测试写入真实节点。通道测试只使用各自创建的临时监听器。
func TestMain(m *testing.M) {
	for _, name := range []string{sessionipc.Env, "MINDFS_ADDR", "MINDFS_CALLER_TOKEN", "MINDFS_MANAGED", "MINDFS_NODE", "MINDFS_CLI", "MINDFS_SKILLS_DIR"} {
		if err := os.Unsetenv(name); err != nil {
			panic(err)
		}
	}
	os.Exit(m.Run())
}
