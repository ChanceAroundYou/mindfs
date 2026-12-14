# Windows 边控端托盘：登录可见与单击唤回
> Scope IDs: G-XY / G-ZE（G-ZE claimed 2026-12-14T04:49Z）




状态：Active
日期：2026-12-10

## 现象

1. 计划任务 `\mindfs` 以 S4U 在 Session 0 启动服务，那里没有 shell，托盘图标不会出现。
2. 托盘已有图标时，再点 Start Menu 图标不会重复启动（单实例），但也**没有任何反应**：
   `focusDesktopWindow` 按启动时的 `cfg.title()` 找窗口，页面加载完成后标题已换成服务端
   节点名，`FindWindowW` 找不到；即使找到，跨进程 `SetForegroundWindow` 也常被前台锁拒绝。
3. 托盘图标只响应双击；单击没有动作，与用户直觉不符。

## 预期行为

- 未启动：点击图标启动前后端，托盘可见。
- 服务已在跑但窗口没开：点击打开前端界面。
- 窗口已打开：点击把它弹到最前并 focus。

## 改动

- 新增 `--desktop-tray`：套壳建好窗口立刻收起，只挂托盘（登录任务用）。
- 新增登录计划任务 `\mindfs-tray`：InteractiveToken + LogonTrigger（延迟 15s），
  只在用户登录会话里跑；服务任务仍是 S4U，互不替代。安装器与 `scripts/deploy-win.sh`
  幂等注册；已装机器用 `mindfs.exe --register-tray` 补注册。
- 跨进程唤回：第二个实例按固定窗口类 `mindfs.tray` 找到托盘进程，先
  `AllowSetForegroundWindow(pid)` 再 `PostMessage` 自定义消息，由窗口所属进程自己
  `SW_RESTORE` + 置顶 + 抢前台。标题与 `webview` 类名仅作老版本回退。
- 托盘单击（`WM_LBUTTONUP`）打开/唤回窗口，不再只认双击。
- 登录任务重复触发（互斥体已存在）时只确认托盘存在，不弹用户已收起的窗口。

## 验证

- `go test ./cli/cmd ./internal/deploy ./server/internal/api`（含 500 行硬线门禁）。
- `GOOS=windows GOARCH=amd64 go build ./cli/cmd`。
- pc 实机：部署后 `mindfs-tray` 进入 Session 1；向托盘窗口投递回调消息模拟单击，
  核对主窗口 `IsWindowVisible` 与前台窗口；再用一次性 InteractiveToken 任务跑
  `mindfs.exe`（无参数），核对第二实例唤回同一条路径。

## 边界

- 不改服务任务的 S4U/Boot 触发（无人登录也要起服务）。
- 不改托盘菜单语义、WS 协议与前端。
- 不在 Session 0 里尝试创建托盘；没有交互登录会话时托盘只能等到下次登录。