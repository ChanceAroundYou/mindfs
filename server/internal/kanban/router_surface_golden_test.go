package kanban

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// Router 工具面不在 cli/cmd 的 surface_inventory golden 里（server/internal 包
// cli 引不到），所以单独钉一份。上一轮 Router 反复发旧工具名、服务器一律拒
// "tool not available"，正是没有任何门禁会报出名字漂移。
func TestRouterToolSurfaceMatchesGolden(t *testing.T) {
	goldenPath := filepath.Join("testdata", "router_surface.json")
	raw, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("读 golden %s 失败：%s", goldenPath, err)
	}
	var want []string
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatalf("解析 golden 失败：%s", err)
	}
	// The project-only reader is never registered on the legacy task surface.
	surface := append(RouterToolSurface(), projectArchiveTool(nil))
	got := make([]string, 0, len(surface))
	for _, spec := range surface {
		got = append(got, spec.Name)
	}
	slices.Sort(got)
	if !slices.Equal(want, got) {
		t.Fatalf("Router 工具面与 golden 不一致 —— 增删改名必须同步更新 golden 与 Router 提示词。\n  golden:  %v\n  current: %v", want, got)
	}
}
