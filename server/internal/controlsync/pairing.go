package controlsync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"mindfs/internal/brand"
	"mindfs/server/internal/config"
)

// PairRequest 是「把本机接到某个主控端」需要人提供的全部输入。
//
// 没有做自动发现（用户裁定：手动填一次 URL，之后自动）：UDP 广播在 Windows 防火墙、
// 多网段、Docker 网桥下可靠不了，而「一次填错」的代价远小于「每次启动都可能连错机器」。
type PairRequest struct {
	PrimaryURL string // 形如 https://home.xiaokubao.space/mindfs（含部署前缀）
	Token      string // 主控端 token_file 的内容
	InstanceID string // 本机在 /edges 名单里的名字，留空取主机名
	CAFile     string // 自签/内网 CA；留空用系统根
	// NodeName 是安装向导里填的节点名。非空时在落盘前向主控查重 —— 旧流程把查重
	// 「延迟到配对时」却没真的补做，这里让承诺成立。Web 配对页不带这个名字，行为不变。
	NodeName string

	// 可选的控制器归属声明。留空（旧 edge 的常态）时探测请求完全不带这些头，
	// 主控端也不会触碰绑定表。显式配置时把本机 controller 身份与所管账户
	// 一起送过去，让配对在写 token 之前就能撞出 409。
	ControllerID         string   `json:"controller_id,omitempty"`
	ControllerInstanceID string   `json:"controller_instance_id,omitempty"`
	ControllerGeneration int64    `json:"controller_generation,omitempty"`
	Accounts             []string `json:"accounts,omitempty"`
	Takeover             bool     `json:"takeover,omitempty"`
}

// PairResult 是配对成功后可展示的事实，不含 token。
type PairResult struct {
	InstanceID   string `json:"instance_id"`
	PrimaryURL   string `json:"primary_url"`
	PrimaryBuild string `json:"primary_build_version"`
	HeadRev      int64  `json:"head_rev"`
	NodeName     string `json:"node_name,omitempty"`
}

// 配对过程中每个网络动作的上限。配对人就坐在机器前面等结果，超过这个数说明地址或
// 证书有问题，早报错比挂着好。
const pairProbeTimeout = 10 * time.Second

// ErrPairUnreachable 把「连不上/证书不认」与「连上了但对端拒绝」分开。
// 前者是网络或 URL 写错（HTTP 502），后者是 token 或配置不对（HTTP 400），
// 界面上要给的是两条完全不同的处置建议。
var ErrPairUnreachable = errors.New("control_sync: primary unreachable")

// Pair 完成一次边控端配对：探活 → 验 token → 落 token → 改 config.json。
//
// 顺序是有意的：
//   - **先验证再落盘**。任何一步失败都不该在磁盘上留下半个配对（一个能读出来、
//     却永远同步不上的 token 文件，会把「没配对」伪装成「配对了」）。
//   - **token 先于 config**。反过来会留下「config 说已配对、token 不存在」的状态，
//     而那种状态下 cli 会直接拒绝启动 —— 界面都没了，用户只能改文件。
//
// 三种失败要分开说，因为处置完全不同：地址不通（网络/证书）、token 不对（要重新
// 拷一份）、主控端没开同步（要去主控端开）。混成一句「配对失败」等于让人猜。
func Pair(ctx context.Context, req PairRequest, tokenFile, configPath string) (PairResult, error) {
	primaryURL := strings.TrimSpace(req.PrimaryURL)
	if primaryURL == "" {
		return PairResult{}, errors.New("control_sync: primary_url is required")
	}
	if strings.TrimSpace(configPath) == "" {
		return PairResult{}, errors.New("control_sync: config path is required to persist pairing")
	}
	if strings.TrimSpace(tokenFile) == "" {
		return PairResult{}, errors.New("control_sync: token_file is required")
	}
	token := strings.TrimSpace(req.Token)
	if err := ValidateSyncToken(token); err != nil {
		return PairResult{}, err
	}
	base, err := parsePrimaryURL(primaryURL)
	if err != nil {
		return PairResult{}, err
	}
	instanceID := strings.TrimSpace(req.InstanceID)
	if instanceID == "" {
		instanceID = hostnameOrEmpty()
	}
	if instanceID == "" {
		return PairResult{}, errors.New("control_sync: instance_id is required (hostname unavailable)")
	}

	client, err := newSyncHTTPClient(strings.TrimSpace(req.CAFile))
	if err != nil {
		return PairResult{}, err
	}
	client.Timeout = pairProbeTimeout

	if err := probePrimaryHealth(ctx, client, base); err != nil {
		return PairResult{}, err
	}
	head, err := probePrimaryHead(ctx, client, base, token, instanceID, req)
	if err != nil {
		return PairResult{}, err
	}
	if head.SchemaVersion != SyncSchemaVersion {
		return PairResult{}, fmt.Errorf(
			"control_sync: primary speaks sync schema v%d, this build speaks v%d — upgrade the older side first",
			head.SchemaVersion, SyncSchemaVersion)
	}
	nodeName := strings.TrimSpace(req.NodeName)
	if nodeName != "" {
		available, reason, err := probeNodeName(ctx, client, base, nodeName)
		if err != nil {
			return PairResult{}, err
		}
		if !available {
			return PairResult{}, fmt.Errorf("control_sync: node name %q is unavailable: %s", nodeName, reason)
		}
	}

	oldToken, tokenReadErr := os.ReadFile(tokenFile)
	hadOldToken := tokenReadErr == nil
	if err := WriteSyncTokenFile(tokenFile, token); err != nil {
		return PairResult{}, err
	}
	result := PairResult{
		InstanceID:   instanceID,
		PrimaryURL:   primaryURL,
		PrimaryBuild: head.BuildVersion,
		HeadRev:      head.HeadRev,
		NodeName:     nodeName,
	}
	if err := config.UpdateJSONFile(configPath, func(doc map[string]any) error {
		return applyPairing(doc, result, strings.TrimSpace(req.CAFile), tokenFile)
	}); err != nil {
		// 配置没写成，token 不能留在盘上：它会让「配对失败」看起来像已经配上了，
		// 而且下次启动会拿一个主控端并不接受的 token 去同步。恢复原状（原本没有
		// token 就删掉）比留下半个配对安全。
		var restoreErr error
		if hadOldToken {
			restoreErr = os.WriteFile(tokenFile, oldToken, 0o600)
		} else {
			restoreErr = os.Remove(tokenFile)
			if errors.Is(restoreErr, os.ErrNotExist) {
				restoreErr = nil
			}
		}
		if restoreErr != nil {
			return PairResult{}, fmt.Errorf("%w（同时回滚 token 失败：%v）", err, restoreErr)
		}
		return PairResult{}, err
	}
	return result, nil
}

// applyPairing 把配对结果合并进 config.json 的对象。
//
// 只碰 control_sync 这一段和「role 被写成 worker」这一种情况：用户手写的 router /
// live_compact / channels 不属于配对的职责范围，丢一个都是配置漂移。
func applyPairing(doc map[string]any, result PairResult, caFile, tokenFile string) error {
	// 边缘要出页面（主控端不可达时靠它继续用），而 role=worker 的节点根本不注入
	// 静态目录 —— 留着 worker 会让「配对成功」表现为一个 403 的空页面。
	// 三角色模型里边控就是 role=edge；旧值 control + control_sync.role=edge 仍能归一，
	// 但新写回配置直接用新值，避免继续制造两套表达。
	if role, _ := doc["role"].(string); strings.EqualFold(strings.TrimSpace(role), "worker") {
		doc["role"] = "edge"
	}
	section, ok := doc["control_sync"].(map[string]any)
	if !ok {
		section = map[string]any{}
		doc["control_sync"] = section
	}
	section["enabled"] = true
	section["role"] = "edge"
	section["instance_id"] = result.InstanceID
	section["primary_url"] = result.PrimaryURL
	section["token_file"] = tokenFile
	if caFile == "" {
		delete(section, "ca_file")
	} else {
		section["ca_file"] = caFile
	}
	if name := strings.TrimSpace(result.NodeName); name != "" {
		node, _ := doc["node"].(map[string]any)
		if node == nil {
			node = map[string]any{}
			doc["node"] = node
		}
		node["name"] = name
	}
	return nil
}

// probePrimaryHealth 用 /health 判定对端到底是控制节点还是运行节点。
//
// /health 是唯一安全的探活目标：无需鉴权、永不 404，而且会如实报出 role。
// /api/node-info 在 worker 上是 403，用它探活会把每个运行节点都当成「离线」。
func probePrimaryHealth(ctx context.Context, client *http.Client, base *url.URL) error {
	endpoint := *base
	endpoint.Path = joinSyncPath(base.Path, "/health")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return fmt.Errorf("control_sync: build health probe: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%w: reach %s: %v", ErrPairUnreachable, endpoint.String(), err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("control_sync: %s returned %d, expected 200 (wrong URL or the primary is not running)",
			endpoint.String(), resp.StatusCode)
	}
	var health struct {
		OK   bool   `json:"ok"`
		Role string `json:"role"`
	}
	if err := json.Unmarshal(body, &health); err != nil {
		return fmt.Errorf("control_sync: %s is not a %s health payload: %w", endpoint.String(), brand.Name(), err)
	}
	if !health.OK {
		return fmt.Errorf("control_sync: %s reports unhealthy", endpoint.String())
	}
	if role := strings.ToLower(strings.TrimSpace(health.Role)); role != "controller" && role != "control" {
		return fmt.Errorf("control_sync: %s is role=%q, pairing requires a controller node",
			endpoint.String(), strings.TrimSpace(health.Role))
	}
	return nil
}

// hostnameOrEmpty 取主机名作为缺省 instance_id。取不到就返回空串，由调用方报错 ——
// 空 instance_id 会让主控端的 /edges 名单里出现一行无名记录。
func hostnameOrEmpty() string {
	name, err := os.Hostname()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(name)
}

// probePrimaryHead 用签名请求验证 token，并取回主控端的身份与 schema。
//
// 401 / 404 的文案要分别点名：前者是 token 拷错了，后者是主控端没开同步 ——
// 两者都表现为「配对失败」，但一个要去重新拷文件，一个要去主控端改配置。
func probePrimaryHead(ctx context.Context, client *http.Client, base *url.URL, token, instanceID string, claim PairRequest) (HeadInfo, error) {
	endpoint := *base
	endpoint.Path = joinSyncPath(base.Path, "/api/control-sync/head")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return HeadInfo{}, fmt.Errorf("control_sync: build head probe: %w", err)
	}
	// 旧 edge 不带账户头 → 主控端完全不碰 binding。
	// 显式带账户时身份三元组必须齐，否则让主控端回 400 而不是静默跳过。
	if len(claim.Accounts) > 0 {
		req.Header.Set("X-MindFS-Controller-ID", strings.TrimSpace(claim.ControllerID))
		req.Header.Set("X-MindFS-Controller-Instance", strings.TrimSpace(claim.ControllerInstanceID))
		req.Header.Set("X-MindFS-Controller-Generation", strconv.FormatInt(claim.ControllerGeneration, 10))
		req.Header.Set("X-MindFS-Accounts", strings.Join(claim.Accounts, ","))
		if claim.Takeover {
			req.Header.Set("X-MindFS-Takeover", "1")
		}
	}
	if err := SignSyncRequest(req, token, instanceID, nil, time.Now()); err != nil {
		return HeadInfo{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return HeadInfo{}, fmt.Errorf("%w: reach %s: %v", ErrPairUnreachable, endpoint.String(), err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return HeadInfo{}, errors.New("control_sync: the primary rejected this token (401) — copy token_file again")
	case http.StatusNotFound:
		return HeadInfo{}, errors.New("control_sync: the primary has control sync disabled (404) — enable it there first")
	default:
		return HeadInfo{}, fmt.Errorf("control_sync: %s returned %d: %s",
			endpoint.String(), resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var head HeadInfo
	if err := json.Unmarshal(body, &head); err != nil {
		return HeadInfo{}, fmt.Errorf("control_sync: decode head from %s: %w", endpoint.String(), err)
	}
	return head, nil
}

// ProbePrimary 在安装阶段验证「主控地址 + token」是否真的可用，但不落盘。
//
// 与 Pair 的区别只在最后一步：Pair 验证通过后写 token 与 config，这里什么都不写，
// 只把结论交给安装器 —— 用户在向导里点「验证」时不该已经改了本机配置。
// 三步与 Pair 完全一致，避免「验证时说可用、配对时又失败」的两套判断。
func ProbePrimary(ctx context.Context, primaryURL, token, caFile string) error {
	primaryURL = strings.TrimSpace(primaryURL)
	if primaryURL == "" {
		return errors.New("control_sync: primary_url is required")
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return errors.New("control_sync: sync token is required")
	}
	if err := ValidateSyncToken(token); err != nil {
		return err
	}
	base, err := parsePrimaryURL(primaryURL)
	if err != nil {
		return err
	}
	client, err := newSyncHTTPClient(strings.TrimSpace(caFile))
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	client.Timeout = pairProbeTimeout

	if err := probePrimaryHealth(ctx, client, base); err != nil {
		return err
	}
	instanceID := hostnameOrEmpty()
	if instanceID == "" {
		instanceID = "installation"
	}
	_, err = probePrimaryHead(ctx, client, base, token, instanceID, PairRequest{})
	return err
}

// ProbeNodeName 向主控查询某个节点名是否可用。
//
// 安装阶段必须能证明「这个名字在主控上没被占用」；旧的 Deferred 放行把它变成了一句
// 空头承诺 —— 配对流程过去并不真的补做查重。现在把它做成真实请求，主控不可达就
// 如实报错，而不是假装通过。
func ProbeNodeName(ctx context.Context, primaryURL, name, caFile string) (available bool, reason string, err error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return false, "", errors.New("control_sync: node name is required")
	}
	base, err := parsePrimaryURL(strings.TrimSpace(primaryURL))
	if err != nil {
		return false, "", err
	}
	client, err := newSyncHTTPClient(strings.TrimSpace(caFile))
	if err != nil {
		return false, "", err
	}
	defer client.CloseIdleConnections()
	client.Timeout = pairProbeTimeout
	return probeNodeName(ctx, client, base, name)
}

// probeNodeName 用调用方已配好的 client 查重。Pair 复用同一条连接与 CA 配置 ——
// 自签主控上再新建一个不带 CA 的 client 会把「名称可用」误报成连不上。
func probeNodeName(ctx context.Context, client *http.Client, base *url.URL, name string) (available bool, reason string, err error) {
	endpoint := *base
	endpoint.Path = joinSyncPath(base.Path, "/api/nodes/validate-name")
	payload, err := json.Marshal(map[string]string{"name": name})
	if err != nil {
		return false, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(payload))
	if err != nil {
		return false, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return false, "", fmt.Errorf("%w: reach %s: %v", ErrPairUnreachable, endpoint.String(), err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	if resp.StatusCode != http.StatusOK {
		return false, "", fmt.Errorf("control_sync: %s returned %d: %s",
			endpoint.String(), resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var parsed struct {
		Available bool   `json:"available"`
		Reason    string `json:"reason"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return false, "", fmt.Errorf("control_sync: decode validate-name from %s: %w", endpoint.String(), err)
	}
	if !parsed.Available {
		reason := strings.TrimSpace(parsed.Reason)
		if reason == "" {
			reason = "该节点名已在主控上存在"
		}
		return false, reason, nil
	}
	return true, parsed.Reason, nil
}
