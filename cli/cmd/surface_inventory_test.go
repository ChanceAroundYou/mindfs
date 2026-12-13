package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"testing"

	"mindfs/internal/agentskills"
)

// surfaceInventory 是「能力面」的三份清单：MCP 工具名、CLI 动词、内嵌 skill 名。
// 门禁把当前能力面与已提交的 golden 比对 —— 改了能力面却没同步 golden（= 没联动
// 更新文档）就红。开发者加工具 / 动词 / skill 时必须同步更新 golden。
type surfaceInventory struct {
	MCPTools []string `json:"mcp_tools"`
	CLIVerbs []string `json:"cli_verbs"`
	Skills   []string `json:"skills"`
}

// currentSurfaceInventory 从代码派生当前能力面，不写死 —— 否则门禁只是两份硬编码
// 清单互比，抓不到漂移。
func currentSurfaceInventory() surfaceInventory {
	tools := newMCPToolset(nil, "", "").tools()
	mcp := make([]string, 0, len(tools))
	for _, tool := range tools {
		mcp = append(mcp, tool.Name)
	}
	skillMetas := agentskills.List()
	skills := make([]string, 0, len(skillMetas))
	for _, meta := range skillMetas {
		skills = append(skills, meta.Name)
	}
	verbs := slices.Clone(agentCLIVerbs)
	sort.Strings(mcp)
	sort.Strings(skills)
	sort.Strings(verbs)
	return surfaceInventory{MCPTools: mcp, CLIVerbs: verbs, Skills: skills}
}

func TestSurfaceInventoryMatchesGolden(t *testing.T) {
	goldenPath := filepath.Join("testdata", "surface_inventory.json")
	raw, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("读 golden %s 失败：%v —— 首次建立时把当前能力面写进该文件并提交", goldenPath, err)
	}
	var golden surfaceInventory
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatalf("解析 golden 失败：%v", err)
	}
	current := currentSurfaceInventory()
	sections := []struct {
		name       string
		want, got  []string
	}{{"mcp_tools", golden.MCPTools, current.MCPTools}, {"cli_verbs", golden.CLIVerbs, current.CLIVerbs}, {"skills", golden.Skills, current.Skills}}
	for _, section := range sections {
		if !slices.Equal(section.want, section.got) {
			t.Fatalf("%s 与 golden 不一致 —— 能力面变了必须同步更新 golden（文档联动门禁）。\n  golden:  %v\n  current: %v", section.name, section.want, section.got)
		}
	}
}