package profile

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

// configDoc 只解析校验需要的那部分字段；其余键原样忽略。
type configDoc struct {
	Role        *string         `json:"role"`
	ControlSync *controlSyncDoc `json:"control_sync"`
	Enrollment  *enrollmentDoc  `json:"enrollment"`
}

type enrollmentDoc struct {
	ControllerURL *string         `json:"controller_url"`
	InstanceID    *string         `json:"instance_id"`
	Role          *string         `json:"role"`
	Relay         *relayDoc       `json:"relay"`
	ControlSync   *controlSyncDoc `json:"control_sync"`
}

type relayDoc struct {
	Enabled   *bool   `json:"enabled"`
	Name      *string `json:"name"`
	TokenFile *string `json:"token_file"`
	CAFile    *string `json:"ca_file"`
}

type controlSyncDoc struct {
	Enabled    *bool   `json:"enabled"`
	Role       *string `json:"role"`
	InstanceID *string `json:"instance_id"`
	PrimaryURL *string `json:"primary_url"`
	TokenFile  *string `json:"token_file"`
	CAFile     *string `json:"ca_file"`
}

func roleForFile(path string) (string, error) {
	role, _, err := analyzeFile(path, false)
	return role, err
}

// analyzeFile 解析并校验一份 config.json。paired=false 是 P1-A 的宽松档：
// 未配对的 edge（缺 instance_id/primary_url/token）仍可启动，只给 warning。
func analyzeFile(path string, paired bool) (role string, warnings []string, err error) {
	payload, readErr := os.ReadFile(path)
	if readErr != nil {
		return "", nil, fmt.Errorf("profile: read %s: %w", path, readErr)
	}
	var doc configDoc
	if decodeErr := json.Unmarshal(payload, &doc); decodeErr != nil {
		return "", nil, fmt.Errorf("profile: decode %s: %w", path, decodeErr)
	}
	return effectiveRole(doc, paired)
}

// effectiveRole 把配置翻成实际职责，并强制矩阵约束。
//
// 显式 role=controller 又带 control_sync.role=edge 属于自相矛盾；历史的 edge 写法
// （role 缺省或 control + control_sync.role=edge）仍然兼容。
//
// paired=false 时 edge 不要求 instance_id/primary_url 齐全（未配对 pending 允许启动）；
// paired=true 时这些字段缺失直接报错。
func effectiveRole(doc configDoc, paired bool) (string, []string, error) {
	rawRole := ""
	if doc.Role != nil {
		rawRole = strings.TrimSpace(*doc.Role)
	}
	if rawRole == "" && doc.Enrollment != nil {
		rawRole = strings.TrimSpace(stringValue(doc.Enrollment.Role))
	}
	nodeRole, explicitController, err := parseNodeRole(rawRole)
	if err != nil {
		return "", nil, err
	}
	cs := effectiveControlSyncDoc(doc)
	csPresent := cs != nil
	warnings, err := validateRelayDoc(doc, nodeRole, paired)
	if err != nil {
		return "", nil, err
	}
	csEnabled := false
	csRole := "primary"
	if csPresent {
		csEnabled = cs.Enabled == nil || *cs.Enabled
		if cs.Role != nil {
			csRole = strings.ToLower(strings.TrimSpace(*cs.Role))
		}
		switch csRole {
		case "", "primary":
			csRole = "primary"
		case "edge":
		default:
			return "", nil, fmt.Errorf("control_sync.role 未知值 %q（只允许 primary|edge）", stringValue(cs.Role))
		}
	}
	edgeViaControlSync := csEnabled && csRole == "edge"

	switch nodeRole {
	case "worker":
		if csEnabled {
			return "", nil, errors.New("worker profile 不得启用 control_sync（worker 只提供数据面）")
		}
		return "worker", warnings, nil
	case "edge":
		if !csPresent || !csEnabled {
			// 独立的 enrollment 边控不强制本地控制面副本；旧的裸 role=edge 仍然非法。
			if doc.Enrollment != nil && doc.Enrollment.Relay != nil {
				return "edge", warnings, nil
			}
			return "", nil, errors.New("edge profile 必须启用 control_sync")
		}
		_, edgeWarnings, edgeErr := edgeResult(cs, paired)
		return "edge", append(warnings, edgeWarnings...), edgeErr
	case "controller":
		if edgeViaControlSync {
			if explicitController {
				return "", nil, errors.New("role=controller 不得配 control_sync.role=edge；要边控请显式写 role=edge")
			}
			// 旧写法：role 缺省/control + control_sync.role=edge，等价 edge。
			_, edgeWarnings, edgeErr := edgeResult(cs, paired)
			return "edge", append(warnings, edgeWarnings...), edgeErr
		}
		return "controller", warnings, nil
	default:
		return "", nil, fmt.Errorf("未知 role %q", rawRole)
	}
}

// effectiveControlSyncDoc 兼容 enrollment.control_sync 写法，根级优先。
func effectiveControlSyncDoc(doc configDoc) *controlSyncDoc {
	if doc.ControlSync != nil {
		return doc.ControlSync
	}
	if doc.Enrollment != nil {
		return doc.Enrollment.ControlSync
	}
	return nil
}

// validateRelayDoc 校验独立的 relay 拨出配置：worker 合法，controller 不拨；
// control_sync 仍由上面的角色矩阵单独校验，两者不互相豁免。
func validateRelayDoc(doc configDoc, role string, paired bool) ([]string, error) {
	if doc.Enrollment == nil || doc.Enrollment.Relay == nil {
		return nil, nil
	}
	r := doc.Enrollment.Relay
	enabled := r.Enabled == nil || *r.Enabled
	if !enabled {
		return nil, nil
	}
	if role != "worker" && role != "edge" {
		return nil, errors.New("enrollment.relay 只允许 worker 或 edge 使用（controller 不拨出隧道）")
	}
	var warnings []string
	if paired {
		if strings.TrimSpace(stringValue(doc.Enrollment.InstanceID)) == "" {
			return nil, errors.New("enrollment.relay 缺少 instance_id")
		}
		if strings.TrimSpace(stringValue(r.TokenFile)) == "" {
			return nil, errors.New("enrollment.relay 缺少 token_file")
		}
	} else {
		if strings.TrimSpace(stringValue(r.TokenFile)) == "" {
			warnings = append(warnings, "enrollment.relay.token_file 为空（未登记，不会拨出隧道）")
		}
	}
	return warnings, nil
}

// edgeResult 检查 edge 的控制面同步字段。宽松档只要求段存在且启用，缺关键字段给 warning；
// 严格档（已配对运行时）把缺失当错误。
func edgeResult(cs *controlSyncDoc, paired bool) (string, []string, error) {
	var warnings []string
	missingInstance := strings.TrimSpace(stringValue(cs.InstanceID)) == ""
	missingPrimary := strings.TrimSpace(stringValue(cs.PrimaryURL)) == ""
	if paired {
		if missingInstance {
			return "", nil, errors.New("edge profile 缺少 control_sync.instance_id")
		}
		if missingPrimary {
			return "", nil, errors.New("edge profile 缺少 control_sync.primary_url")
		}
		return "edge", nil, nil
	}
	if missingInstance {
		warnings = append(warnings, "control_sync.instance_id 为空（未配对，启动后进入配对流程）")
	}
	if missingPrimary {
		warnings = append(warnings, "control_sync.primary_url 为空（未配对，启动后进入配对流程）")
	}
	return "edge", warnings, nil
}

// parseNodeRole 显式解析节点 role。explicitController 区分「明确写 controller」与
// 「缺省/旧值 control」，后者仍兼容 control_sync.role=edge 的旧 edge 表达。
func parseNodeRole(raw string) (role string, explicitController bool, err error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return "controller", false, nil
	case "controller":
		return "controller", true, nil
	case "control": // 改造前的旧值，等价 controller
		return "controller", false, nil
	case "worker":
		return "worker", false, nil
	case "edge":
		return "edge", false, nil
	default:
		return "", false, fmt.Errorf("未知 role %q（只允许 controller|worker|edge，旧值 control 兼容）", raw)
	}
}

func stringValue(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
