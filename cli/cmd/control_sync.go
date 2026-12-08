package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"mindfs/internal/deploy"
	"mindfs/internal/profile"
	"mindfs/server/app"
)

// controlSyncTokenFileName 是 token_file 的缺省文件名，落在 <config-dir>/mindfs/ 下。
// 与 control_sync.db 同目录：一份是同步索引，一份是进它门的钥匙。
const controlSyncTokenFileName = "control_sync.token"

// errSyncTokenMissing 表示 token_file 不存在或内容为空 —— 两种情况对主节点是同一件事
// （该生成一份新的），对边缘端则都要报错（边缘的密钥只能由人放进去）。
var errSyncTokenMissing = errors.New("control_sync: token file missing")

// effectiveConfigPath 返回本进程实际读的 config.json 路径：显式 -config 优先，
// 否则用 internal/profile 解析出的当前 profile 配置。配对要把 control_sync 段写回
// 这个文件 —— 写到别处等于「配对成功」写进一份没人读的文件，重启后回到原样。
func effectiveConfigPath(explicit string) string {
	if path := strings.TrimSpace(explicit); path != "" {
		return path
	}
	dir, err := autoStartConfigDir()
	if err != nil {
		return ""
	}
	sel, err := profile.NewStore(dir).Resolve("")
	if err != nil {
		return ""
	}
	return sel.ConfigPath
}

// pairInstanceID 决定配对写回的同步身份。
//
// 优先级：显式 --instance-id → 配置里已有的 instance_id（重装/升级必须保持身份，
// 否则主控会把同一台机器当成新设备、旧 relay 名也被自己占着）→ 安装向导里的节点名
// → 主机名。
//
// 「已有 instance_id 等于主机名」不算真身份：它只是过去从主机名兜底来的缺省值。
// Windows 中文主机名在这一档会一路退化：relay 名 slug 为空，主控只能走哈希兜底。
// 所以在能拿到用户选的节点名时，用它纠正，而不是继续沿用主机名。
func pairInstanceID(flagValue, nodeName, configPath string) string {
	if id := strings.TrimSpace(flagValue); id != "" {
		return id
	}
	host, _ := os.Hostname()
	host = strings.TrimSpace(host)
	if id := syncInstanceIDFromConfig(configPath); id != "" && !strings.EqualFold(id, host) {
		return id
	}
	if name := strings.TrimSpace(nodeName); name != "" {
		return name
	}
	return host
}

// syncInstanceIDFromConfig 读 config.json 里已有的同步身份；读不到返回空串。
func syncInstanceIDFromConfig(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil || len(strings.TrimSpace(string(raw))) == 0 {
		return ""
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return ""
	}
	section, _ := doc["control_sync"].(map[string]any)
	if section == nil {
		return ""
	}
	id, _ := section["instance_id"].(string)
	return strings.TrimSpace(id)
}

// controlSyncOptions 把 config.json 的 control_sync 段翻成启动参数。
//
// 两条默认行为（用户裁定）：
//   - 没写 control_sync 段时**默认启用**，只对控制面节点成立。同步搬的是整份控制面
//     （含口令 hash），worker 不持有它，开着只会得到一个永远转发的角色。
//   - role 缺省 primary。主节点的 token 由装配层在该路径上生成（首次上线不该要求
//     用户先手搓密钥）；边缘的 token 由配对流程落到 token_file，还没配上时进
//     「等配对」档（PendingPairing）—— 服务照常起、只挂配对端点，见下面的 default 分支。
func controlSyncOptions(cfg startupConfig, nodeRole string, sel profile.Selection) (*app.ControlSyncOptions, error) {
	cs := cfg.ControlSync
	enabled := true
	if cs != nil && cs.Enabled != nil {
		enabled = *cs.Enabled
	}
	// 这里只判断唯一需要分叉的那一档：根 module 不能 import server/internal，
	// 拿不到 nodeinfo.Normalize。语义与它一致 —— 小写去空白后是 "worker" 才是 worker，
	// 零值与未知值都按 control 处理。
	if strings.EqualFold(strings.TrimSpace(nodeRole), "worker") {
		if cs != nil && enabled {
			return nil, errors.New("worker profile 不得启用 control_sync（worker 只提供数据面）")
		}
		return nil, nil
	}
	if !enabled {
		return nil, nil
	}
	var instanceID, primaryURL, caFile, tokenFile, relayName, relayBaseURL string
	role := "primary"
	if cs != nil {
		if v := strings.TrimSpace(stringValue(cs.Role)); v != "" {
			role = v
		}
		instanceID = strings.TrimSpace(stringValue(cs.InstanceID))
		primaryURL = strings.TrimSpace(stringValue(cs.PrimaryURL))
		caFile = strings.TrimSpace(stringValue(cs.CAFile))
		tokenFile = strings.TrimSpace(stringValue(cs.TokenFile))
		relayName = strings.TrimSpace(stringValue(cs.RelayName))
		relayBaseURL = strings.TrimSpace(stringValue(cs.RelayBaseURL))
	}
	if tokenFile == "" {
		// 缺省 token 必须落在本次启动解析出的 profile 运行时目录：legacy default
		// 沿用 <config-dir>/control_sync.token，新 profile 用 profiles/<name>/。
		if strings.TrimSpace(sel.TokenDir) == "" {
			return nil, errors.New("control_sync: resolve config dir")
		}
		tokenFile = filepath.Join(sel.TokenDir, controlSyncTokenFileName)
	}
	opts := &app.ControlSyncOptions{
		Enabled:      true,
		Role:         role,
		InstanceID:   instanceID,
		PrimaryURL:   primaryURL,
		CAFile:       caFile,
		TokenFile:    tokenFile,
		ConfigPath:   sel.ConfigPath,
		RelayName:    relayName,
		RelayBaseURL: relayBaseURL,
	}
	token, err := readSyncToken(tokenFile)
	switch {
	case err == nil:
		opts.Token = token
	case !errors.Is(err, errSyncTokenMissing):
		return nil, err
	default:
		// 主节点：交给装配层在同一个路径上生成。
		//
		// 边缘：**不拒绝启动**，切成「等配对」—— 那台机器上还没有 token，唯一能拿到
		// token 的路径是它自己的配对页面，而页面要先起得来。这里返回错误会把用户关在
		// 门外：服务起不来，也就没有地方填那个表单。
		if strings.EqualFold(role, "edge") {
			opts.Enabled = false
			opts.PendingPairing = true
		}
	}
	return opts, nil
}

// readSyncToken 从 token_file 读密钥。文件内容只有一个 token，允许行尾换行
// （用 `echo` 生成时几乎必然带上）。
//
// 「文件不存在」与「文件为空」都包成 errSyncTokenMissing：调用方对它们的处理
// 是同一件事，而错误文案要能指出是哪一种，否则排查时只能盯着一个路径猜。
func readSyncToken(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", fmt.Errorf("%w: token_file path is empty", errSyncTokenMissing)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("%w: read token_file: %v", errSyncTokenMissing, err)
		}
		return "", fmt.Errorf("control_sync: read token_file: %w", err)
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return "", fmt.Errorf("%w: token_file %q is empty", errSyncTokenMissing, path)
	}
	return token, nil
}

func stringValue(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// installTokenFile 返回当前 profile 的 control_sync token 路径。
// 与 controlSyncOptions 用同一条解析：写到别处等于「配对成功」写进一份没人读的文件。
func installTokenFile() (string, error) {
	dir, err := autoStartConfigDir()
	if err != nil {
		return "", err
	}
	sel, err := profile.NewStore(dir).Resolve("")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(sel.TokenDir) == "" {
		return "", errors.New("control_sync: 解析 token 目录失败")
	}
	return filepath.Join(sel.TokenDir, controlSyncTokenFileName), nil
}

// installTokenValue 取配对 token 的值：优先显式 --token-file，其次当前 profile 的 token 文件。
//
// 只接受路径不接受值本身（见 verifyPrimary 的说明）。「两处都没有」包成 errSyncTokenMissing，
// 调用方据此区分「用户还没提供」与「提供了但读不了」。
func installTokenValue(explicit string) (string, error) {
	if path := strings.TrimSpace(explicit); path != "" {
		value, err := readSyncToken(path)
		if err == nil {
			return value, nil
		}
		if !errors.Is(err, errSyncTokenMissing) {
			return "", fmt.Errorf("读取 token 文件失败: %w", err)
		}
	}
	path, err := installTokenFile()
	if err != nil {
		return "", err
	}
	value, err := readSyncToken(path)
	if err != nil {
		if errors.Is(err, errSyncTokenMissing) {
			return "", fmt.Errorf("需要提供配对 token：本机还没有可用的 token 文件: %w", err)
		}
		return "", err
	}
	return value, nil
}

// writeVerifyResult 把验证结论落成 JSON，供 NSIS 在失败时把原因展示给用户。
// 诊断信息只写错误文本，不含 token。
func writeVerifyResult(path string, err error) {
	if strings.TrimSpace(path) == "" {
		return
	}
	payload := map[string]any{"ok": err == nil}
	if err != nil {
		payload["error"] = err.Error()
	}
	raw, marshalErr := json.Marshal(payload)
	if marshalErr != nil {
		return
	}
	_ = os.WriteFile(path, raw, 0o644)
}

// runVerifyPrimaryCommand 实现 --verify-primary：安装向导的「验证」按钮。
//
// 真实验证主控可达、角色是 controller、token 被接受、节点名未被占用 —— 任何一步失败
// 都以非零退出码报出，绝不在「验证不通过」时把结论说成可用。它只验证、不落盘：
// 用户点「验证」时本机配置不该被改。
//
// token 只从 --token-file 取；留空（或那个文件还没有内容）时读本机已有的 token 文件：
// 升级安装不必让用户再把同一个密钥粘一遍。
func runVerifyPrimaryCommand(args []string) (bool, error) {
	if len(args) == 0 || args[0] != "--verify-primary" {
		return false, nil
	}
	flags := flag.NewFlagSet("verify-primary", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	primary := flags.String("primary", "", "primary controller URL")
	tokenFileFlag := flags.String("token-file", "", "token file; empty or missing reads the existing token file")
	caFile := flags.String("ca-file", "", "optional CA file")
	nodeName := flags.String("node-name", "", "optional node name to check availability")
	out := flags.String("out", "", "write the verification result as JSON to this file")
	if err := flags.Parse(args[1:]); err != nil {
		return true, errors.New("usage: mindfs --verify-primary --primary URL [--token-file FILE] [--ca-file FILE] [--node-name NAME] [--out FILE]")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	err := verifyPrimary(ctx, *primary, *tokenFileFlag, *caFile, *nodeName)
	writeVerifyResult(*out, err)
	return true, err
}

// verifyPrimary 只接受 token 文件路径，不接受 token 本身：同步通道搬运的是整份控制面
// （含口令 hash），仓库既有约定是「token 只认 token_file，不提供内联字段也不做 flag」
// （见 cli/cmd/startup.go 的 ControlSyncConfig 注释）——密钥不该出现在进程参数里。
// NSIS 把用户粘进去的令牌写进 $PLUGINSDIR 下的临时文件，用完即删。
// 显式给的路径读不到内容时沿用本机已有 token（升级安装不必重贴）；读失败但不是「没有」
// 时如实报错，不能把权限问题伪装成「你没填」。
func verifyPrimary(ctx context.Context, primary, tokenFile, caFile, nodeName string) error {
	token, err := installTokenValue(tokenFile)
	if err != nil {
		return err
	}
	if err := app.VerifyPrimaryForInstall(ctx, primary, token, caFile); err != nil {
		return err
	}
	if strings.TrimSpace(nodeName) == "" {
		return nil
	}
	available, reason, err := app.VerifyNodeNameForInstall(ctx, primary, nodeName, caFile)
	if err != nil {
		return err
	}
	if !available {
		if strings.TrimSpace(reason) == "" {
			reason = "该节点名已在主控上存在"
		}
		return fmt.Errorf("节点名不可用：%s", reason)
	}
	return nil
}

// runInstallStateCommand 实现 --install-state：把安装向导预填需要的本机现状打成
// 一行一个 key=value 的文本。NSIS 不接 JSON 插件，这种格式能用 FileRead + StrCpy 读。
//
// paired=1 表示 config 里有 control_sync.primary_url 且本机已有 token：升级安装的
// 用户可以把「主控连接」页留空直接下一步，不必重新贴一次密钥。
func runInstallStateCommand(args []string) (bool, error) {
	if len(args) == 0 || args[0] != "--install-state" {
		return false, nil
	}
	flags := flag.NewFlagSet("install-state", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	configFlag := flags.String("config", "", "mindfs config.json; defaults to the standard path")
	out := flags.String("out", "", "write state to this file instead of stdout")
	if err := flags.Parse(args[1:]); err != nil {
		return true, errors.New("usage: mindfs --install-state [--config FILE] [--out FILE]")
	}
	path := effectiveConfigPath(*configFlag)
	var doc map[string]any
	if strings.TrimSpace(path) != "" {
		if raw, err := os.ReadFile(path); err == nil {
			_ = json.Unmarshal(raw, &doc)
		}
	}
	var primaryURL, nodeName string
	var addr string
	if section, ok := doc["control_sync"].(map[string]any); ok {
		primaryURL, _ = section["primary_url"].(string)
	}
	if node, ok := doc["node"].(map[string]any); ok {
		nodeName, _ = node["name"].(string)
	}
	addr, _ = doc["addr"].(string)
	port := ""
	if p, err := deploy.NormalizeListenAddr(addr); err == nil {
		// 提取端口
		if _, portStr, err := net.SplitHostPort(p); err == nil {
			port = portStr
		}
	} else if addr != "" {
		port = addr
	}
	if port == "" {
		port = "7331"
	}
	hasToken := false
	if tokenFile, err := installTokenFile(); err == nil {
		if _, err := readSyncToken(tokenFile); err == nil {
			hasToken = true
		}
	}
	paired := hasToken && strings.TrimSpace(primaryURL) != ""
	lines := []string{
		fmt.Sprintf("paired=%d", boolInt(paired)),
		fmt.Sprintf("has_token=%d", boolInt(hasToken)),
		"primary_url=" + strings.TrimSpace(primaryURL),
		"node_name=" + strings.TrimSpace(nodeName),
		"addr=" + strings.TrimSpace(addr),
		"port=" + port,
	}
	text := strings.Join(lines, "\r\n") + "\r\n"
	if strings.TrimSpace(*out) == "" {
		_, err := io.WriteString(os.Stdout, text)
		return true, err
	}
	return true, os.WriteFile(*out, []byte(text), 0o644)
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// runApplyPairingCommand 实现 --apply-pairing：安装向导「下一步」时完成配对。
//
// 走的是与 Web 配对页同一条 controlsync.Pair：探活 → 验 token → 查重 → 落 token →
// 写 config，任何一步失败都回滚，不留「config 说已配对、token 不存在」的半状态。
// token 留空时沿用本机已有 token（升级场景）。
func runApplyPairingCommand(args []string) (bool, error) {
	if len(args) == 0 || args[0] != "--apply-pairing" {
		return false, nil
	}
	flags := flag.NewFlagSet("apply-pairing", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	configFlag := flags.String("config", "", "mindfs config.json; defaults to the standard path")
	primary := flags.String("primary", "", "primary controller URL")
	tokenFileFlag := flags.String("token-file", "", "token file; empty or missing reads the existing token file")
	caFile := flags.String("ca-file", "", "optional CA file")
	nodeName := flags.String("node-name", "", "node name")
	instanceID := flags.String("instance-id", "", "sync instance id; defaults to the hostname")
	if err := flags.Parse(args[1:]); err != nil {
		return true, errors.New("usage: mindfs --apply-pairing --primary URL [--token-file FILE] [--node-name NAME] [--instance-id ID] [--config FILE]")
	}
	if strings.TrimSpace(*primary) == "" {
		return true, errors.New("--apply-pairing 需要 --primary")
	}
	path := effectiveConfigPath(*configFlag)
	if path == "" {
		return true, errors.New("找不到 config.json 路径")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return true, fmt.Errorf("创建配置目录失败: %w", err)
	}
	tokenFile, err := installTokenFile()
	if err != nil {
		return true, err
	}
	tokenValue, err := installTokenValue(*tokenFileFlag)
	if err != nil {
		if errors.Is(err, errSyncTokenMissing) {
			return true, errors.New("--apply-pairing 需要 --token-file：本机还没有可用的 token 文件")
		}
		return true, err
	}
	instID := pairInstanceID(*instanceID, *nodeName, path)
	if instID == "" {
		return true, errors.New("无法确定 instance_id：主机名为空，请用 --instance-id 指定")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := app.PairEdgeForInstall(ctx, *primary, tokenValue, *nodeName, instID, *caFile, tokenFile, path); err != nil {
		return true, fmt.Errorf("配对失败: %w", err)
	}
	return true, nil
}
