package main

import (
	"errors"
	"net"
	"strconv"
	"strings"

	"mindfs/internal/deploy"
)

// addrConfigKey 是托盘「设置监听地址」写进 config.json 的那个键。
//
// 单一来源：服务、桌面壳、托盘都从这一处读监听地址（见 SetupConfigMutations 的
// 注释）。写错键名不会报错，只会让新地址被静默忽略、服务继续绑旧端口。
const addrConfigKey = "addr"

// defaultListenAddr 是当前地址缺失时的预填值，与安装器缺省一致。
const defaultListenAddr = "0.0.0.0:7331"

// listenAddrDialogInitial 是对话框的预填值：当前 config.addr（host 与 port 都在里面），
// 空值退回边控端默认。预填的是「当前生效值」而不是某个写死的常量 —— 否则用户
// 每次打开看到的都是默认端口，改完一次就再也看不出自己原来在哪。
func listenAddrDialogInitial(addr string) string {
	if trimmed := strings.TrimSpace(addr); trimmed != "" {
		return trimmed
	}
	return defaultListenAddr
}

// resolveListenAddr 把用户在托盘对话框里输入的地址解析并归一成 config.addr 的值。
//
// 这是「输入解析 → 生成 addr 字符串」那一步的纯函数，不碰 Windows、不碰文件、
// 不碰网络，所以能在 Linux 上逐条钉住校验分支。校验必须比 net.SplitHostPort
// 更严：SplitHostPort 只判形状，":7331"（空 host）、"127.0.0.1:abc"（非数字端口）、
// "127.0.0.1:70000"（超范围）在它眼里全都合法，放过去就是服务启动时才暴露的
// "missing port in address" / "too many colons in address"，而对话框已经关了。
//
// 归一化交给 deploy.NormalizeListenAddr，不自己拼字符串：它负责 IPv6 补回方括号
// （[::1]:7331 少了方括号 net.Listen 报 too many colons）。注意本对话框**不收裸端口**
// ——NormalizeListenAddr 那条「裸数字补 0.0.0.0」的分支属于安装向导（只收集端口），
// 这里要求显式 host:port，否则「空 host」就无从校验。
func resolveListenAddr(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", errors.New("地址不能为空")
	}
	host, portStr, err := net.SplitHostPort(value)
	if err != nil {
		return "", errors.New("地址格式无效，请使用 host:port，例如 0.0.0.0:7331")
	}
	if strings.TrimSpace(host) == "" {
		return "", errors.New("host 不能为空，例如 0.0.0.0:7331 或 127.0.0.1:7331")
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return "", errors.New("端口必须是数字，例如 0.0.0.0:7331")
	}
	if port <= 0 || port > 65535 {
		return "", errors.New("端口超出范围 1-65535")
	}
	return deploy.NormalizeListenAddr(value)
}

// applyListenAddr 把用户输入写进 doc 的 addrConfigKey，返回落盘的值。
//
// 「写哪个配置键」这一步也留成纯函数：doc 是 configfile.Update 交给回调的那个
// map，键名写错时这里就是唯一的失败点，值得在测试里钉住而不是等装到机器上
// 才发现「保存成功但地址没变」。
func applyListenAddr(doc map[string]any, raw string) (string, error) {
	if doc == nil {
		return "", errors.New("config document is nil")
	}
	addr, err := resolveListenAddr(raw)
	if err != nil {
		return "", err
	}
	doc[addrConfigKey] = addr
	return addr, nil
}
