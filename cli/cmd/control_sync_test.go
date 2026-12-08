package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mindfs/internal/profile"
)

// csTestSelection 构造一个 TokenDir 落在当前 XDG 配置目录的 Selection，供
// controlSyncOptions 的缺省 token_file 用例使用。
func csTestSelection(t *testing.T, configPath string) profile.Selection {
	t.Helper()
	dir, err := autoStartConfigDir()
	if err != nil {
		return profile.Selection{ConfigPath: configPath}
	}
	return profile.Selection{ConfigPath: configPath, Dir: dir, StateDir: dir, TokenDir: dir}
}

func strPtr(v string) *string { return &v }

// 关闭时必须完全不碰 token_file：配置文件里留着路径、机器上暂时没有这个文件
// （或换了机器），不该让整台机器起不来。
func TestControlSyncOptionsDisabledIgnoresTokenFile(t *testing.T) {
	cfg := startupConfig{ControlSync: &startupControlSyncConfig{
		Enabled:   boolPtr(false),
		TokenFile: strPtr(filepath.Join(t.TempDir(), "missing.token")),
	}}
	opts, err := controlSyncOptions(cfg, "control", csTestSelection(t, ""))
	if err != nil {
		t.Fatalf("关闭时不该读 token：%v", err)
	}
	if opts != nil {
		t.Fatalf("关闭时应返回 nil，得到 %+v", opts)
	}
}

// 主控端默认打开（用户裁定）：没写 control_sync 段也当作 primary + 启用。
// token 不在这里生成 —— 生成要落盘，属于启动装配（server/app），而这里是
// 配置翻译。所以 Token 空 + TokenFile 指向默认路径，由装配层负责补。
func TestControlSyncOptionsDefaultEnabledForControl(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	opts, err := controlSyncOptions(startupConfig{}, "control", csTestSelection(t, ""))
	if err != nil {
		t.Fatalf("controlSyncOptions: %v", err)
	}
	if opts == nil || !opts.Enabled {
		t.Fatalf("opts = %+v，主控端未配置时应默认启用", opts)
	}
	if opts.Role != "primary" {
		t.Fatalf("role = %q，默认应是 primary", opts.Role)
	}
	if opts.Token != "" {
		t.Fatalf("token = %q，配置翻译不该自己造密钥", opts.Token)
	}
	want := filepath.Join(dir, "mindfs", "control_sync.token")
	if opts.TokenFile != want {
		t.Fatalf("token_file = %q，应落到 %q", opts.TokenFile, want)
	}
}

// worker 节点不跑同步：它不是控制面节点，起了也只会被装配层拒绝。
func TestControlSyncOptionsWorkerStaysOff(t *testing.T) {
	opts, err := controlSyncOptions(startupConfig{}, "worker", csTestSelection(t, ""))
	if err != nil || opts != nil {
		t.Fatalf("opts=%+v err=%v，worker 应 (nil,nil)", opts, err)
	}
}

// 显式关闭仍然管用 —— 默认开不等于不能关。
func TestControlSyncOptionsExplicitDisableWins(t *testing.T) {
	cfg := startupConfig{ControlSync: &startupControlSyncConfig{Enabled: boolPtr(false)}}
	opts, err := controlSyncOptions(cfg, "control", csTestSelection(t, ""))
	if err != nil || opts != nil {
		t.Fatalf("opts=%+v err=%v，显式关闭应 (nil,nil)", opts, err)
	}
}

// token 只从文件读，行尾换行要吃掉（`echo` 生成的文件几乎必然带）。
func TestControlSyncOptionsReadsTokenFile(t *testing.T) {
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "sync.token")
	if err := os.WriteFile(tokenPath, []byte("  s3cret-token-0123456789\n"), 0o600); err != nil {
		t.Fatalf("write token: %v", err)
	}
	cfg := startupConfig{ControlSync: &startupControlSyncConfig{
		Enabled:    boolPtr(true),
		Role:       strPtr("edge"),
		InstanceID: strPtr("hasee"),
		PrimaryURL: strPtr("https://home.example:7331"),
		CAFile:     strPtr("/etc/mindfs/ca.pem"),
		TokenFile:  strPtr(tokenPath),
	}}
	opts, err := controlSyncOptions(cfg, "control", csTestSelection(t, ""))
	if err != nil {
		t.Fatalf("controlSyncOptions: %v", err)
	}
	if opts == nil || !opts.Enabled {
		t.Fatalf("opts = %+v，应已启用", opts)
	}
	if opts.Token != "s3cret-token-0123456789" {
		t.Fatalf("token = %q，应去掉首尾空白", opts.Token)
	}
	if opts.Role != "edge" || opts.InstanceID != "hasee" ||
		opts.PrimaryURL != "https://home.example:7331" || opts.CAFile != "/etc/mindfs/ca.pem" {
		t.Fatalf("字段映射不对：%+v", opts)
	}
}

// relay_name / relay_base_url 要原样带到启动参数里。
//
// 两者语义不同，不能混：relay_name 是**边控端**期望的对外名字（主控可能改名并回写）；
// relay_base_url 是**主控**自己发布节点记录时用的对外基址（通常留空，从拨进来的
// 请求里推）。映射断了的表现是「配了不生效、也不报错」—— 只能靠这条钉住。
func TestControlSyncOptionsCarriesRelayFields(t *testing.T) {
	tokenPath := filepath.Join(t.TempDir(), "sync.token")
	if err := os.WriteFile(tokenPath, []byte("s3cret-token-0123456789"), 0o600); err != nil {
		t.Fatalf("write token: %v", err)
	}
	cfg := startupConfig{ControlSync: &startupControlSyncConfig{
		Enabled:      boolPtr(true),
		Role:         strPtr("edge"),
		InstanceID:   strPtr("hasee"),
		PrimaryURL:   strPtr("https://home.example:7331"),
		TokenFile:    strPtr(tokenPath),
		RelayName:    strPtr("  office-pc  "),
		RelayBaseURL: strPtr(" https://home.example/mindfs "),
	}}
	opts, err := controlSyncOptions(cfg, "control", csTestSelection(t, ""))
	if err != nil {
		t.Fatalf("controlSyncOptions: %v", err)
	}
	if opts == nil {
		t.Fatal("opts = nil")
	}
	if opts.RelayName != "office-pc" {
		t.Fatalf("RelayName = %q，应去掉首尾空白", opts.RelayName)
	}
	if opts.RelayBaseURL != "https://home.example/mindfs" {
		t.Fatalf("RelayBaseURL = %q", opts.RelayBaseURL)
	}
}

// 边缘读不到密钥：进「等配对」而不是拒绝启动。
//
// 边缘的 token 是别人给的，本机生成不出来。但拒绝启动会把用户关在门外 —— 唯一能
// 拿到 token 的路径是这台机器自己的配对页面，而页面要先起得来。所以这里返回一档
// 「服务照常起、不启同步、只挂配对端点」。
func TestControlSyncOptionsEdgeMissingTokenFileAwaitsPairing(t *testing.T) {
	cfg := startupConfig{ControlSync: &startupControlSyncConfig{
		Enabled:   boolPtr(true),
		Role:      strPtr("edge"),
		TokenFile: strPtr(filepath.Join(t.TempDir(), "missing.token")),
	}}
	opts, err := controlSyncOptions(cfg, "control", csTestSelection(t, "/etc/mindfs/config.json"))
	if err != nil {
		t.Fatalf("未配对边缘不该在这里失败：%v", err)
	}
	if opts == nil || !opts.PendingPairing || opts.Enabled {
		t.Fatalf("opts = %+v，应为「等配对」：不启同步、挂配对端点", opts)
	}
	if opts.Role != "edge" || opts.ConfigPath != "/etc/mindfs/config.json" {
		t.Fatalf("opts = %+v，配对要能写回同一个 config.json", opts)
	}
}

// 主节点读不到 token 不算失败：装配层会生成一份（首次上线不该要求用户先手搓密钥）。
func TestControlSyncOptionsPrimaryMissingTokenFileIsGeneratedLater(t *testing.T) {
	dir := t.TempDir()
	tokPath := filepath.Join(dir, "missing.token")
	cfg := startupConfig{ControlSync: &startupControlSyncConfig{
		Enabled:   boolPtr(true),
		Role:      strPtr("primary"),
		TokenFile: strPtr(tokPath),
	}}
	opts, err := controlSyncOptions(cfg, "control", csTestSelection(t, ""))
	if err != nil {
		t.Fatalf("primary 缺 token_file 不该在这里失败：%v", err)
	}
	if opts == nil || opts.Token != "" || opts.TokenFile != tokPath {
		t.Fatalf("opts = %+v，应留给装配层在该路径生成", opts)
	}
}

// 空 token 文件与「文件不存在」同一档：都等于还没配对。
func TestControlSyncOptionsEmptyTokenFileAwaitsPairing(t *testing.T) {
	tokenPath := filepath.Join(t.TempDir(), "sync.token")
	if err := os.WriteFile(tokenPath, []byte(" \n\t\n"), 0o600); err != nil {
		t.Fatalf("write token: %v", err)
	}
	cfg := startupConfig{ControlSync: &startupControlSyncConfig{
		Enabled:   boolPtr(true),
		Role:      strPtr("edge"),
		TokenFile: strPtr(tokenPath),
	}}
	opts, err := controlSyncOptions(cfg, "control", csTestSelection(t, ""))
	if err != nil {
		t.Fatalf("空 token 文件应按未配对处理：%v", err)
	}
	if opts == nil || !opts.PendingPairing || opts.Enabled {
		t.Fatalf("opts = %+v，应为「等配对」", opts)
	}
}

func TestControlSyncOptionsRejectsWorkerWithEnabledControlSync(t *testing.T) {
	_, err := controlSyncOptions(startupConfig{ControlSync: &startupControlSyncConfig{
		Enabled: boolPtr(true),
	}}, "worker", csTestSelection(t, ""))
	if err == nil {
		t.Fatal("worker + enabled control_sync must be an explicit error, not nil")
	}
	if _, err := controlSyncOptions(startupConfig{ControlSync: &startupControlSyncConfig{
		Enabled: boolPtr(false),
	}}, "worker", csTestSelection(t, "")); err != nil {
		t.Fatalf("worker + disabled control_sync should be allowed: %v", err)
	}
}

// 没配 token_file 时沿用默认路径（主节点）或留空（边缘，由装配层报缺 token）。
func TestControlSyncOptionsWithoutTokenFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	opts, err := controlSyncOptions(startupConfig{ControlSync: &startupControlSyncConfig{
		Enabled: boolPtr(true),
	}}, "control", csTestSelection(t, ""))
	if err != nil {
		t.Fatalf("controlSyncOptions: %v", err)
	}
	want := filepath.Join(dir, "mindfs", "control_sync.token")
	if opts == nil || opts.Token != "" || opts.TokenFile != want {
		t.Fatalf("opts = %+v，token_file 缺省应为 %q", opts, want)
	}
}

// 配对写回的必须是本进程真正读的那份 config.json：显式 -config 优先，
// 否则缺省路径。写错文件的表现是「配对成功、重启后回到原样」，没有报错。
func TestEffectiveConfigPathPrefersExplicitFlag(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)

	if got := effectiveConfigPath("/etc/mindfs/custom.json"); got != "/etc/mindfs/custom.json" {
		t.Fatalf("显式 -config 应优先，got %q", got)
	}
	want := filepath.Join(dir, "mindfs", "profiles", "default", "config.json")
	if got := effectiveConfigPath(""); got != want {
		t.Fatalf("缺省路径 = %q，want %q", got, want)
	}
	if got := effectiveConfigPath("   "); got != want {
		t.Fatalf("空白 -config 应按未提供处理，got %q", got)
	}
}

// 安装向导预填：本机已配对时 state 必须如实报出来（NSIS 据此允许留空跳过）。
func TestInstallStateReportsExistingPairing(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	root := filepath.Join(dir, "mindfs")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := `{"control_sync":{"primary_url":"https://home.example/mindfs"},"node":{"name":"书房 PC"}}`
	if err := os.WriteFile(filepath.Join(root, "config.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "control_sync.token"), []byte("0123456789abcdef0123456789abcdef\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "state.txt")
	handled, err := runInstallStateCommand([]string{"--install-state", "--out", out})
	if !handled || err != nil {
		t.Fatalf("handled=%v err=%v", handled, err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, want := range []string{"paired=1", "has_token=1", "primary_url=https://home.example/mindfs", "node_name=书房 PC"} {
		if !strings.Contains(text, want) {
			t.Fatalf("state 缺 %q：%q", want, text)
		}
	}
}

// 没有 token 时不能报 paired —— 否则向导会放行一台实际还没配上的机器。
func TestInstallStateWithoutTokenIsNotPaired(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	root := filepath.Join(dir, "mindfs")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := `{"control_sync":{"primary_url":"https://home.example/mindfs"}}`
	if err := os.WriteFile(filepath.Join(root, "config.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "state.txt")
	if _, err := runInstallStateCommand([]string{"--install-state", "--out", out}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(out)
	if strings.Contains(string(raw), "paired=1") {
		t.Fatalf("没有 token 却报 paired：%q", string(raw))
	}
	if !strings.Contains(string(raw), "primary_url=https://home.example/mindfs") {
		t.Fatalf("仍应带出已配主控地址：%q", string(raw))
	}
}

// token 留空且本机没有 token 文件时，「验证」必须报错，不能静默放行。
func TestVerifyPrimaryWithoutAnyTokenFails(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	err := verifyPrimary(context.Background(), "http://127.0.0.1:1", "", "", "")
	if err == nil || !strings.Contains(err.Error(), "token") {
		t.Fatalf("err=%v，缺 token 时应明确报错", err)
	}
}

// 配对身份不能退化成主机名：重装时沿用已有身份，首次配对用安装向导里的节点名。
// 现场故障：hasee 重装后 instance_id 变成中文主机名，主控把它当成新设备，
// 旧 relay 名被自己占着，最终发布出一个恒 404 的 "relay-" 节点。
func TestPairInstanceIDPrecedence(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.json")
	host, _ := os.Hostname()
	host = strings.TrimSpace(host)

	writeID := func(id string) {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"control_sync": map[string]any{"instance_id": id}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cfg, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	writeID("edge-01")
	if got := pairInstanceID("", "hasee", cfg); got != "edge-01" {
		t.Fatalf("已有身份应被沿用，got %q", got)
	}
	if got := pairInstanceID("explicit", "hasee", cfg); got != "explicit" {
		t.Fatalf("显式 --instance-id 优先，got %q", got)
	}

	// 主机名兜底值不是真身份：安装向导给了节点名就用它纠正。
	writeID(host)
	if got := pairInstanceID("", "hasee", cfg); got != "hasee" {
		t.Fatalf("主机名兜底值应被节点名替换，got %q", got)
	}

	if err := os.Remove(cfg); err != nil {
		t.Fatal(err)
	}
	if got := pairInstanceID("", "hasee", cfg); got != "hasee" {
		t.Fatalf("没有配置时用节点名，got %q", got)
	}
	if host != "" {
		if got := pairInstanceID("", "", cfg); got != host {
			t.Fatalf("没有节点名时才回落到主机名，got %q", got)
		}
	}
}
