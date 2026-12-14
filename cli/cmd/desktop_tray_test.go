package main

import (
	"os"
	"strings"
	"testing"
)

// 2026-12-10 托盘三个症状的回归守卫：
//   - 计划任务拉起的是 Session 0 服务，没有 shell ⇒ 登录任务必须另起一个套壳；
//   - 点托盘图标没反应 ⇒ 左键要打开窗口，不能只认双击；
//   - 再点快捷方式没反应 ⇒ 第二个实例不能按标题找窗口（标题会换成节点名），
//     要走固定的托盘窗口类名，并把前台权转交给窗口所属进程。

func readSource(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(data)
}

func TestTrayLeftClickAndCrossProcessShow(t *testing.T) {
	tray := readSource(t, "tray_windows.go")
	if !strings.Contains(tray, "case wmLButtonUp, wmLButtonDoubleClick:") {
		t.Fatal("托盘左键单击必须打开窗口：只认双击时用户点了没反应")
	}
	if !strings.Contains(tray, `const trayWindowClassName = "mindfs.tray"`) {
		t.Fatal("托盘窗口类名必须是第二个实例能找到的固定值")
	}
	if !strings.Contains(tray, "case trayShowMessage:") && !strings.Contains(tray, "msg == uintptr(trayShowMessage)") {
		t.Fatal("托盘消息过程必须处理跨进程的 ShowDesktopWindow 消息")
	}
}

func TestSecondInstanceFocusesThroughTrayWindow(t *testing.T) {
	desk := readSource(t, "desktop_windows.go")
	focus := readSource(t, "desktop_focus_windows.go")
	for _, want := range []string{
		"findTrayWindow()",
		"deskAllowSetForegroundWindow.Call",
		"trayPostMsgProc.Call(hwnd, uintptr(trayShowMessage), 0, 0)",
	} {
		if !strings.Contains(focus, want) {
			t.Fatalf("desktop_focus_windows.go missing %q", want)
		}
	}
	// 登录任务重复触发时不能把用户已经收起的窗口弹出来。
	if !strings.Contains(desk, "if !cfg.StartHidden {") {
		t.Fatal("desktop_windows.go missing single-instance hidden-start guard")
	}
	// 登录任务首次启动时窗口建好就要收起：建窗口移到了 desktop_webview_windows.go。
	webview := readSource(t, "desktop_webview_windows.go")
	for _, want := range []string{
		"visible := !cfg.StartHidden",
		"deskShowWindow.Call(uintptr(wv.Window()), swHide)",
	} {
		if !strings.Contains(webview, want) {
			t.Fatalf("desktop_webview_windows.go missing %q", want)
		}
	}
}

func TestAutostartRegistersTrayTask(t *testing.T) {
	service := readSource(t, "service_task_windows.go")
	if !strings.Contains(service, "deploy.SetupTrayTaskName") {
		t.Fatal("--register-service 必须一起注册登录托盘任务")
	}
	if !strings.Contains(service, `case "--register-tray":`) {
		t.Fatal("需要 --register-tray 给已装机器补注册，而不是重写正在运行的服务任务")
	}
	deployWin := readSource(t, "../../scripts/deploy-win.sh")
	if !strings.Contains(deployWin, "--register-tray") || !strings.Contains(deployWin, "/tn mindfs-tray") {
		t.Fatal("deploy-win.sh 安装完要补注册并拉起托盘任务")
	}
}
