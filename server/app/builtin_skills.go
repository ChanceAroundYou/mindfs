package app

import (
	"log"
	"path/filepath"

	"mindfs/internal/agentskills"
	"mindfs/server/internal/config"
)

// materializeBuiltInSkills 把二进制内嵌的 Skill 套件物化到
// <install-dir>/skills —— 也就是运行时上下文公布给 harness 的 MINDFS_SKILLS_DIR。
//
// 这是「二进制升级即同步」的唯一路径：wsl/fn/pc 没有源码库，
// 外部 skills 检出一定会漂移，所以物化目录是二进制的专属投影，
// 版本变化时旧文件整体清掉（见 agentskills.MaterializeTo 的 .version 戳）。
//
// 物化失败只记日志、不阻塞启动：Skill 缺失是能力降级，不是节点不可用。
// 返回物化目录，便于调用方记日志与测试断言。
func materializeBuiltInSkills(version string) (string, error) {
	installDir, err := config.MindFSInstallDir()
	if err != nil {
		return "", err
	}
	target := filepath.Join(installDir, "skills")
	if _, err := agentskills.MaterializeTo(target, version); err != nil {
		return "", err
	}
	return target, nil
}

// materializeBuiltInSkillsLogged 是 Start 侧的包装：失败只降级，不抛错。
func materializeBuiltInSkillsLogged(version string) {
	dir, err := materializeBuiltInSkills(version)
	if err != nil {
		log.Printf("[agentskills] 物化内嵌 Skill 失败（能力降级，不影响节点启动）: %v", err)
		return
	}
	log.Printf("[agentskills] 内嵌 Skill 已物化到 %s (version=%s)", dir, version)
}
