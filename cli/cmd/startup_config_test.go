package main

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mindfs/server/app"
)

// writeConfig 在临时的 XDG 配置目录里放一份 config.json。
func writeConfig(t *testing.T, body string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	path := filepath.Join(dir, "mindfs", "config.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// applyRole 只跑 applyStartupConfig 的 role 分支，其余 flag 传 nil
// （它们只在对应字段非 nil 时才被解引用，传 nil 安全）。
func applyRole(cfg startupConfig, explicit map[string]bool) string {
	role := ""
	if err := applyStartupConfig(cfg, explicit, startupFlags{Role: &role}); err != nil {
		panic(err)
	}
	return role
}

// 缺省（不传 -config）必须读 <config-dir>/config.json。
// 这条是踩过坑才写下来的：role 写进 config.json 却不生效，因为
// loadStartupConfig 原来在 path 为空时直接返回，永远不读文件。
// 而且测试必须落在 cli/cmd —— 这才是 make build 装出去的入口；
// server/cmd/mindfs-server 只有 make dev-backend 用，发布二进制里没有它。
func TestLoadStartupConfigReadsDefaultPath(t *testing.T) {
	writeConfig(t, `{"role":"worker"}`)

	cfg, err := loadStartupConfig("")
	if err != nil {
		t.Fatalf("loadStartupConfig(\"\") 出错：%v", err)
	}
	if cfg.Role == nil || *cfg.Role != "worker" {
		t.Fatalf("role 未从缺省 config.json 读到：%+v", cfg.Role)
	}
	if got := applyRole(cfg, map[string]bool{}); got != "worker" {
		t.Fatalf("role 未落到 flag 变量：%q", got)
	}
}

// 缺省路径下文件不存在是常态（单节点机器没有 config.json），不能因此启动失败。
func TestLoadStartupConfigMissingDefaultIsNotAnError(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	cfg, err := loadStartupConfig("")
	if err != nil {
		t.Fatalf("缺省 config.json 不存在却报错：%v", err)
	}
	if cfg.Role != nil {
		t.Fatalf("应为零值配置，却拿到 role=%q", *cfg.Role)
	}
}

// 显式 -config 指向不存在的文件仍然报错 —— 那是操作失误，值得看见。
// 不能与上面那条合并：两者都是 ErrNotExist，但语义相反。
func TestLoadStartupConfigExplicitMissingIsAnError(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	missing := filepath.Join(t.TempDir(), "nope.json")

	if _, err := loadStartupConfig(missing); err == nil {
		t.Fatal("显式 -config 指向缺失文件应当报错，实际静默通过")
	}
}

// flag 优先于文件：显式传 -role 时文件里的值必须被忽略。
// 这是 -config 帮助文本承诺的语义（"command-line flags override file values"）。
func TestExplicitFlagOverridesConfigFile(t *testing.T) {
	writeConfig(t, `{"role":"worker"}`)

	cfg, err := loadStartupConfig("")
	if err != nil {
		t.Fatal(err)
	}
	if got := applyRole(cfg, map[string]bool{"role": true}); got != "" {
		t.Fatalf("显式 flag 应胜出（保留原值），却拿到 role=%q", got)
	}
}

// 未知 role 值在启动入口就拒绝：profile 校验与其他 profile 走同一套矩阵，
// 不再依赖 server/app 的归一化偷偷回落。
func TestUnknownRoleValueIsRejectedAtStartup(t *testing.T) {
	writeConfig(t, `{"role":"nonsense"}`)

	if _, err := loadStartupConfig(""); err == nil {
		t.Fatal("unknown role must fail startup, not pass through")
	}
}

// worker 不允许启用 control_sync；显式 -config 与 legacy default 一样要挡住。
func TestWorkerWithEnabledControlSyncIsRejected(t *testing.T) {
	for _, tc := range []struct {
		name   string
		config string
	}{
		{name: "explicit", config: `{"role":"worker","control_sync":{"enabled":true}}`},
		{name: "legacy default", config: `{"role":"worker","control_sync":{"enabled":true}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", dir)
			explicit := ""
			if tc.name == "explicit" {
				explicit = filepath.Join(dir, "custom.json")
				if err := os.WriteFile(explicit, []byte(tc.config), 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				path := filepath.Join(dir, "mindfs", "config.json")
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(tc.config), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := loadStartupConfig(explicit); err == nil {
				t.Fatalf("%s: worker + enabled control_sync must fail", tc.name)
			}
		})
	}
}

// 发布构建固定从 cli/cmd 进入；server/cmd/mindfs-server 只用于 dev-backend。
// 该边界曾导致启动配置修在错误入口、单测绿但发布二进制不生效。
func TestReleaseAndDevelopmentEntrypointsStaySeparated(t *testing.T) {
	makefile, err := os.ReadFile(filepath.Join("..", "..", "Makefile"))
	if err != nil {
		t.Fatalf("read Makefile: %v", err)
	}
	text := string(makefile)
	build := makeTargetBody(text, "build")
	if !strings.Contains(build, "./cli/cmd") {
		t.Fatalf("release build must use cli/cmd, got:\n%s", build)
	}
	if strings.Contains(build, "server/cmd/mindfs-server") {
		t.Fatalf("release build must not use dev-only server/cmd entrypoint:\n%s", build)
	}
	devBackend := makeTargetBody(text, "dev-backend")
	if !strings.Contains(devBackend, "./server/cmd/mindfs-server") {
		t.Fatalf("dev-backend must use server/cmd/mindfs-server, got:\n%s", devBackend)
	}
	buildAll, err := os.ReadFile(filepath.Join("..", "..", "scripts", "build-all.sh"))
	if err != nil {
		t.Fatalf("read scripts/build-all.sh: %v", err)
	}
	if !strings.Contains(string(buildAll), "./cli/cmd") {
		t.Fatal("release build-all must use cli/cmd")
	}
}

// Router 配置同样遵守 flag > config.json > 默认值；默认值本身由 app 归一化，
// cli/cmd 只负责「有没有把文件里的值放到 flag 变量上」。
func TestRouterConfigFromFileAndFlagPrecedence(t *testing.T) {
	writeConfig(t, `{"router":{"mode":"shadow","agent":"claude","model":"sonnet","effort":"high","turn_timeout":"5s","idle_close":"10m","roots":{"mindfs":"shadow"}}}`)

	cfg, err := loadStartupConfig("")
	if err != nil {
		t.Fatal(err)
	}
	mode, agent, model, effort := "", "", "", ""
	turn, idle := time.Duration(0), time.Duration(0)
	if err := applyStartupConfig(cfg, map[string]bool{}, startupFlags{
		RouterMode: &mode, RouterAgent: &agent, RouterModel: &model, RouterEffort: &effort,
		RouterTurnTimeout: &turn, RouterIdleClose: &idle,
	}); err != nil {
		t.Fatal(err)
	}
	if mode != "shadow" || agent != "claude" || model != "sonnet" || effort != "high" {
		t.Fatalf("router 字符串配置未落盘：mode=%q agent=%q model=%q effort=%q", mode, agent, model, effort)
	}
	if turn != 5*time.Second || idle != 10*time.Minute {
		t.Fatalf("router 时长配置未落盘：turn=%s idle=%s", turn, idle)
	}
	if roots := routerRoots(cfg); roots["mindfs"] != "shadow" {
		t.Fatalf("router roots 未透传：%+v", roots)
	}

	// 显式 flag 胜出：文件里的值必须被忽略。
	mode, turn = "", time.Duration(0)
	if err := applyStartupConfig(cfg, map[string]bool{"router-mode": true, "router-turn-timeout": true}, startupFlags{
		RouterMode: &mode, RouterTurnTimeout: &turn,
	}); err != nil {
		t.Fatal(err)
	}
	if mode != "" || turn != 0 {
		t.Fatalf("显式 flag 应胜出，却拿到 mode=%q turn=%s", mode, turn)
	}
}

// 主动监管只走 config.json（预算属于节点本地部署事实），缺省 = off + 空预算，
// 由 app 归一化成默认值。
func TestRouterSupervisionConfigFromFile(t *testing.T) {
	writeConfig(t, `{"router":{"mode":"coordinate","supervision":{"mode":"shadow","max_retries_per_node":3,"max_actions_per_run":9,"max_actions_per_hour":4,"quota_hold_seconds":600}}}`)
	cfg, err := loadStartupConfig("")
	if err != nil {
		t.Fatal(err)
	}
	mode, retries, runActions, actions, quotaHold := routerSupervision(cfg)
	if mode != "shadow" || retries != 3 || runActions != 9 || actions != 4 || quotaHold != 600 {
		t.Fatalf("supervision 未透传：mode=%q retries=%d run=%d hour=%d quota_hold=%d", mode, retries, runActions, actions, quotaHold)
	}

	writeConfig(t, `{"router":{"mode":"coordinate"}}`)
	cfg, err = loadStartupConfig("")
	if err != nil {
		t.Fatal(err)
	}
	mode, retries, runActions, actions, quotaHold = routerSupervision(cfg)
	if mode != "" || retries != 0 || runActions != 0 || actions != 0 || quotaHold != 0 {
		t.Fatalf("未配置 supervision 应保持空值：mode=%q retries=%d run=%d hour=%d quota_hold=%d", mode, retries, runActions, actions, quotaHold)
	}
}

// 共享主树并行：默认由 flag 的默认值（true）决定，config.json 可以收回串行；
// 显式 flag 永远胜出。
func TestWorkflowParallelMainTreeConfigPrecedence(t *testing.T) {
	writeConfig(t, `{"workflow":{"parallel_main_tree":false}}`)

	cfg, err := loadStartupConfig("")
	if err != nil {
		t.Fatal(err)
	}
	enabled := true
	if err := applyStartupConfig(cfg, map[string]bool{}, startupFlags{WorkflowParallelMainTree: &enabled}); err != nil {
		t.Fatal(err)
	}
	if enabled {
		t.Fatal("workflow.parallel_main_tree=false 没有落到 flag 变量上")
	}

	enabled = true
	if err := applyStartupConfig(cfg, map[string]bool{"workflow-parallel-main-tree": true}, startupFlags{WorkflowParallelMainTree: &enabled}); err != nil {
		t.Fatal(err)
	}
	if !enabled {
		t.Fatal("显式 flag 应胜出，却被文件里的 false 覆盖")
	}
}

// 只读分支并发：默认关闭，config.json 可以打开；显式 flag 永远胜出。
func TestWorkflowParallelBranchesConfigPrecedence(t *testing.T) {
	writeConfig(t, `{"workflow":{"parallel_branches":true}}`)

	cfg, err := loadStartupConfig("")
	if err != nil {
		t.Fatal(err)
	}
	enabled := false
	if err := applyStartupConfig(cfg, map[string]bool{}, startupFlags{WorkflowParallelBranches: &enabled}); err != nil {
		t.Fatal(err)
	}
	if !enabled {
		t.Fatal("workflow.parallel_branches=true 没有落到 flag 变量上")
	}

	enabled = false
	if err := applyStartupConfig(cfg, map[string]bool{"workflow-parallel-branches": true}, startupFlags{WorkflowParallelBranches: &enabled}); err != nil {
		t.Fatal(err)
	}
	if enabled {
		t.Fatal("显式 flag（未打开）应胜出，却被文件里的 true 覆盖")
	}
}

func TestLiveCompactConfigPrecedence(t *testing.T) {
	writeConfig(t, `{"live_compact":{"mode":"shadow","keep_rounds":5,"keep_tail_tokens":40000,"min_block_tokens":3000,"min_body_bytes":2048,"max_drift_messages":64}}`)

	cfg, err := loadStartupConfig("")
	if err != nil {
		t.Fatal(err)
	}
	mode := ""
	keep, minBlock, minBody, maxDrift, keepTail := 0, 0, 0, 0, 0
	flags := startupFlags{
		LiveCompactMode:             &mode,
		LiveCompactKeepRounds:       &keep,
		LiveCompactKeepTailTokens:   &keepTail,
		LiveCompactMinBlockTokens:   &minBlock,
		LiveCompactMinBodyBytes:     &minBody,
		LiveCompactMaxDriftMessages: &maxDrift,
	}
	if err := applyStartupConfig(cfg, map[string]bool{}, flags); err != nil {
		t.Fatal(err)
	}
	if mode != "shadow" || keep != 5 || keepTail != 40000 || minBlock != 3000 || minBody != 2048 || maxDrift != 64 {
		t.Fatalf("live_compact 文件值没有落到 flag 变量上: mode=%q keep=%d keep_tail=%d min_block=%d min_body=%d drift=%d",
			mode, keep, keepTail, minBlock, minBody, maxDrift)
	}

	mode = "on"
	if err := applyStartupConfig(cfg, map[string]bool{"live-compact-mode": true}, flags); err != nil {
		t.Fatal(err)
	}
	if mode != "on" {
		t.Fatal("显式 flag 应胜出，却被文件里的 shadow 覆盖")
	}
}

// 折叠门禁与预算（design §12.6）只走 config.json：没有对应 flag，
// 文件里有值就必须原样落到运行期配置。
func TestLiveCompactRailConfigFromFile(t *testing.T) {
	writeConfig(t, `{"live_compact":{"rail_tokens":120000,"min_fold_bytes":4096,"max_fold_bytes":65536,"large_block_tokens":24000}}`)

	cfg, err := loadStartupConfig("")
	if err != nil {
		t.Fatal(err)
	}
	rail, minFold, maxFold, largeBlock := 0, 0, 0, 0
	flags := startupFlags{
		LiveCompactRailTokens:       &rail,
		LiveCompactMinFoldBytes:     &minFold,
		LiveCompactMaxFoldBytes:     &maxFold,
		LiveCompactLargeBlockTokens: &largeBlock,
	}
	if err := applyStartupConfig(cfg, map[string]bool{}, flags); err != nil {
		t.Fatal(err)
	}
	if rail != 120000 || minFold != 4096 || maxFold != 65536 || largeBlock != 24000 {
		t.Fatalf("门禁/预算文件值没有落地: rail=%d min=%d max=%d large=%d",
			rail, minFold, maxFold, largeBlock)
	}
}

// target_tokens 已并入 keep_tail_tokens（折叠一直折到保护区边缘）。旧键只在
// 没写新键时按别名生效一次，不能静默丢失 —— 否则旧配置重启后折叠深度会变。
func TestLiveCompactTargetTokensIsDeprecatedKeepTailAlias(t *testing.T) {
	writeConfig(t, `{"live_compact":{"target_tokens":90000}}`)
	cfg, err := loadStartupConfig("")
	if err != nil {
		t.Fatal(err)
	}
	keepTail := 0
	if err := applyStartupConfig(cfg, map[string]bool{}, startupFlags{LiveCompactKeepTailTokens: &keepTail}); err != nil {
		t.Fatal(err)
	}
	if keepTail != 90000 {
		t.Fatalf("legacy target_tokens should become keep_tail_tokens, got %d", keepTail)
	}

	writeConfig(t, `{"live_compact":{"target_tokens":90000,"keep_tail_tokens":30000}}`)
	cfg, err = loadStartupConfig("")
	if err != nil {
		t.Fatal(err)
	}
	keepTail = 0
	if err := applyStartupConfig(cfg, map[string]bool{}, startupFlags{LiveCompactKeepTailTokens: &keepTail}); err != nil {
		t.Fatal(err)
	}
	if keepTail != 30000 {
		t.Fatalf("keep_tail_tokens must win over the deprecated alias, got %d", keepTail)
	}
}

// 文件值即将生效但解析不了时必须报错，而不是静默回落到默认值。
func TestRouterConfigInvalidDurationFails(t *testing.T) {
	writeConfig(t, `{"router":{"turn_timeout":"soon"}}`)

	cfg, err := loadStartupConfig("")
	if err != nil {
		t.Fatal(err)
	}
	turn := time.Duration(0)
	if err := applyStartupConfig(cfg, map[string]bool{}, startupFlags{RouterTurnTimeout: &turn}); err == nil {
		t.Fatal("非法 turn_timeout 应当报错")
	}
	// 被显式 flag 覆盖时不报错：坏值不会影响运行结果。
	if err := applyStartupConfig(cfg, map[string]bool{"router-turn-timeout": true}, startupFlags{RouterTurnTimeout: &turn}); err != nil {
		t.Fatalf("被 flag 覆盖的文件坏值不应报错：%v", err)
	}
}

func makeTargetBody(makefile, target string) string {
	var lines []string
	active := false
	for _, line := range strings.Split(makefile, "\n") {
		if !active {
			active = strings.HasPrefix(line, target+":")
			continue
		}
		if line == "" || strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "#") {
			lines = append(lines, line)
			continue
		}
		break
	}
	return strings.Join(lines, "\n")
}

// worker 靠 config.json 里的 web_push_relay_url 把通知交给控制节点；
// 它没有命令行 flag，所以只能由文件填充。
func TestWebPushRelayURLComesFromConfigFile(t *testing.T) {
	writeConfig(t, `{"role":"worker","web_push_relay_url":"  http://192.168.1.6:7331/mindfs/api/web-push/relay  "}`)

	cfg, err := loadStartupConfig("")
	if err != nil {
		t.Fatal(err)
	}
	relay := ""
	if err := applyStartupConfig(cfg, map[string]bool{}, startupFlags{WebPushRelayURL: &relay}); err != nil {
		t.Fatal(err)
	}
	if relay != "http://192.168.1.6:7331/mindfs/api/web-push/relay" {
		t.Fatalf("web_push_relay_url 没有落到启动参数上: %q", relay)
	}
}

// 任务派发默认值（config.json 的 task 段）。没写就是内建 claude + sonnet
// （由 app 归一化）；写了就要落到 flag 变量上，最终进 StartOptions。
func TestTaskConfigFromFile(t *testing.T) {
	writeConfig(t, `{"task":{"agent":"codex","model":"gpt-6.1-terra"}}`)

	cfg, err := loadStartupConfig("")
	if err != nil {
		t.Fatal(err)
	}
	agent, model := "", ""
	if err := applyStartupConfig(cfg, map[string]bool{}, startupFlags{
		TaskAgent: &agent, TaskModel: &model,
	}); err != nil {
		t.Fatal(err)
	}
	if agent != "codex" || model != "gpt-6.1-terra" {
		t.Fatalf("task 配置未落盘：agent=%q model=%q", agent, model)
	}
}

// M2/M4 的入口配置只在 config.json：没有命令行开关，也不碰其他配置段。
func TestFeishuM2M4ConfigComesFromFileOnly(t *testing.T) {
	writeConfig(t, `{
		"channels":{"feishu":{
			"bindings":[{"chat_id":"oc_1","node_id":"fn","root_id":"docs"}],
			"default_root_id":"proj",
			"project_picker_ttl_hours":48,
			"project_picker_max":4,
			"inbound_per_minute":20,
			"inbound_burst":5,
			"relay_token":"012345678901234567890123456789012345"
		}},
		"feishu_relay_url":"  http://127.0.0.1:7331/mindfs/api/channels/feishu/relay  ",
		"feishu_node_id":" fn "
	}`)

	cfg, err := loadStartupConfig("")
	if err != nil {
		t.Fatal(err)
	}
	var (
		enabled                                          = false
		owner, lark, root, token, relayURL, nodeID       string
		cardHours, ttlHours, pickerMax, perMinute, burst int
		bindings                                         []app.FeishuBinding
	)
	flags := startupFlags{
		FeishuEnabled:          &enabled,
		FeishuOwnerOpenID:      &owner,
		FeishuLarkCLI:          &lark,
		FeishuCardTTLHours:     &cardHours,
		FeishuBindings:         &bindings,
		FeishuDefaultRootID:    &root,
		FeishuPickerTTLHours:   &ttlHours,
		FeishuPickerMax:        &pickerMax,
		FeishuInboundPerMinute: &perMinute,
		FeishuInboundBurst:     &burst,
		FeishuRelayToken:       &token,
		FeishuRelayURL:         &relayURL,
		FeishuNodeID:           &nodeID,
	}
	if err := applyStartupConfig(cfg, map[string]bool{}, flags); err != nil {
		t.Fatal(err)
	}
	opts := feishuOptions(flags)
	if len(opts.Bindings) != 1 || opts.Bindings[0] != (app.FeishuBinding{ChatID: "oc_1", NodeID: "fn", RootID: "docs"}) {
		t.Fatalf("bindings 未落盘: %+v", opts.Bindings)
	}
	if opts.DefaultRootID != "proj" || opts.PickerTTL != 48*time.Hour || opts.PickerMax != 4 {
		t.Fatalf("选择卡配置未落盘: root=%q ttl=%v max=%d", opts.DefaultRootID, opts.PickerTTL, opts.PickerMax)
	}
	if opts.InboundRatePerMinute != 20 || opts.InboundBurst != 5 {
		t.Fatalf("入口限速未落盘: %d/%d", opts.InboundRatePerMinute, opts.InboundBurst)
	}
	if len(opts.RelayToken) != 36 {
		t.Fatalf("relay token 未落盘: len=%d", len(opts.RelayToken))
	}
	if relayURL != "http://127.0.0.1:7331/mindfs/api/channels/feishu/relay" || nodeID != "fn" {
		t.Fatalf("根级 relay 配置未落盘: url=%q node=%q", relayURL, nodeID)
	}
	for _, name := range []string{
		"feishu-bindings", "feishu-default-root-id", "feishu-project-picker-ttl-hours",
		"feishu-project-picker-max", "feishu-inbound-per-minute", "feishu-inbound-burst",
		"feishu-relay-token", "feishu-relay-url", "feishu-node-id",
	} {
		if flag.Lookup(name) != nil {
			t.Fatalf("%s 不应有命令行开关", name)
		}
	}

	// 缺省值：不配就是 24h / 5 / 30 / 10，跨节点关闭。
	writeConfig(t, `{}`)
	cfg, err = loadStartupConfig("")
	if err != nil {
		t.Fatal(err)
	}
	root, token, relayURL, nodeID = "", "", "", ""
	ttlHours, pickerMax, perMinute, burst = 0, 0, 0, 0
	bindings = nil
	defaults := startupFlags{
		FeishuBindings:         &bindings,
		FeishuDefaultRootID:    &root,
		FeishuPickerTTLHours:   &ttlHours,
		FeishuPickerMax:        &pickerMax,
		FeishuInboundPerMinute: &perMinute,
		FeishuInboundBurst:     &burst,
		FeishuRelayToken:       &token,
		FeishuRelayURL:         &relayURL,
		FeishuNodeID:           &nodeID,
	}
	if err := applyStartupConfig(cfg, map[string]bool{}, defaults); err != nil {
		t.Fatal(err)
	}
	fallback := feishuOptions(defaults)
	if fallback.PickerTTL != 24*time.Hour || fallback.PickerMax != 5 || fallback.InboundRatePerMinute != 30 || fallback.InboundBurst != 10 {
		t.Fatalf("缺省值不对: ttl=%v max=%d rate=%d burst=%d", fallback.PickerTTL, fallback.PickerMax, fallback.InboundRatePerMinute, fallback.InboundBurst)
	}
	if fallback.RelayToken != "" || relayURL != "" || nodeID != "" {
		t.Fatal("缺省必须关闭跨节点中继")
	}

	// 短 token 直接拒绝，且错误里不能回显 token。
	writeConfig(t, `{"channels":{"feishu":{"relay_token":"short"}}}`)
	cfg, err = loadStartupConfig("")
	if err != nil {
		t.Fatal(err)
	}
	token = ""
	if err := applyStartupConfig(cfg, map[string]bool{}, startupFlags{FeishuRelayToken: &token}); err == nil {
		t.Fatal("短 token 必须报错")
	} else if strings.Contains(err.Error(), "short") {
		t.Fatalf("错误里不能回显 token: %v", err)
	}
}

func TestExposedAddrWarning(t *testing.T) {
	for _, tc := range []struct {
		addr string
		want bool
	}{
		{addr: "0.0.0.0:7331", want: true},
		{addr: ":7331", want: true},
		{addr: "127.0.0.1:7331"},
		{addr: "192.168.1.6:7331"},
		{addr: ""},
	} {
		got := exposedAddrWarning(&tc.addr)
		if tc.want && !strings.Contains(got, "all interfaces") {
			t.Fatalf("addr=%q warning=%q", tc.addr, got)
		}
		if !tc.want && got != "" {
			t.Fatalf("addr=%q unexpected warning %q", tc.addr, got)
		}
	}
	if got := exposedAddrWarning(nil); got != "" {
		t.Fatalf("nil addr warning = %q", got)
	}
}
