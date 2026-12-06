package main

import (
	"fmt"
	"os"
	"path/filepath"
)

// resolveManagedRootID 在带位置参数（root）时把它登记为受管目录并返回 rootID；
// 没有位置参数时返回空串，与三处调用点原先的 `rootID := ""` + `if hasRootArg` 等价。
//
// 从 main() 里搬出来的原因只是 500 行硬线：三处调用（复用已在跑的服务 / 后台起服务 /
// 前台起服务）此前各自内联了同一段 filepath.Abs → addManagedDir → 打印。
//
// 搬移不改行为，逐字保留的是：两处 stderr 错误文案（直接打 err.Error()，不包前缀）、
// stdout 的 "added managed directory:" 与其 RootPath 实参、os.Exit(1) 的退出码。
// 三处唯一的真实差异是失败时要不要先 cancel()，所以那个钩子由调用方给：
// 前台路径传 cancel，另两处传 nil。
func resolveManagedRootID(hasRootArg bool, root, addr string, useTLS bool, onFail func()) string {
	if !hasRootArg {
		return ""
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		if onFail != nil {
			onFail()
		}
		fmt.Fprintln(os.Stderr, err.Error())
		os.Exit(1)
	}
	rootInfo, err := addManagedDir(addr, useTLS, absRoot)
	if err != nil {
		if onFail != nil {
			onFail()
		}
		fmt.Fprintln(os.Stderr, err.Error())
		os.Exit(1)
	}
	fmt.Fprintln(os.Stdout, "added managed directory:", rootInfo.RootPath)
	return rootInfo.ID
}
