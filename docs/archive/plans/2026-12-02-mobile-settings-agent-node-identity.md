# 移动端设置安全区、Agent 配置合并与节点页身份修正

> Scope IDs: G-UP（claimed 2026-12-02T13:53Z）

> 状态：Completed（已归档；位置即真值，本行只作历史）。当时只本地提交，未 push、未部署、未重启任何节点。

## 症状

1. 移动端设置页全屏后页头与关闭键顶到状态栏下方，无法点击。
2. Agent 的配置、供应商和模型在设置页里是三个重叠页签；侧栏菜单没有入口，设置页也没有必要重复提供配置。
3. 节点管理页：
   - 手机经 nginx 访问主控时，页面显示主控的「本机身份」和 `127.0.0.1:7331` 启动错误；
   - 主控 `home` 在手机页面上被标成「本机」，但它不是手机本身；
   - `fn` 没有 relay 身份，仍被当作可远程管理的节点；
   - `pc-wsl` 带着与 Windows edge 共用的陈旧 `instanceId=pc`，显示必然失败的「接管」；
   - 接管按钮与排序按钮在窄屏上换行成竖排，间距拥挤。

## 改动

### 移动端设置

- `SettingsPage.css` 的 `max-width: 700px` 分支：`height: 100dvh`，页头顶部加
  `env(safe-area-inset-top)`，内容底部加 `env(safe-area-inset-bottom)`。

### Agent 配置合并

- `FileTreeSettingsMenu` 增加单一「Agent 配置与模型」入口，调用
  `openAgentConfigFlow("config")`。
- `AgentConfigPopover` 的详情只剩两个页签：`config`（配置）与 `models`（模型）。
  「配置」把原来的切换、备份、同步收敛到同一页：可切换配置列表与切换按钮、默认收起
  的「新建备份」表单、共享配置同步状态；「模型」承载 API 供应商、自定义模型与测试。
  旧的 `flow="provider"` 深链保留，直接落到模型页。
- 选择 Agent 时预取供应商与自定义模型，并保留配置里记录的默认供应商；进配置页时
  预热备份表单的默认文件来源与环境变量，展开不再等待。
- 设置页的 `AgentSettingsSection` 只保留安装和更新；不再渲染配置浮层。

### 节点页

- 服务端 `/api/node-info` 增加 `local`：只有直连回环且不带任何代理转发头时为
  true。`/local/api/*` 的守卫改用同一判据，nginx 转发的远端请求不再能读取主控的
  本地身份与启动错误。
- 前端记录 `local`，节点行标记在本机直连时显示「本机」，否则显示「当前节点」；
  远端页面隐藏「本机身份」区。
- worker/edge 的 `/health` 在没有 control_sync 身份时回落到 relay 的 instance id，
  让接入 relay 的 worker 能被远端识别。
- 探活发现 worker/edge 没有 `instanceId` 时清掉节点表里的陈旧值，避免把控制指令
  发给共用同一实例名的另一个节点。
- 角色选择器与接管按钮改到独立的身份操作行，图标操作行不换行、上下移按钮成组；
  不可用原因只放进 `title`，行内改为一条「未接入 relay，暂不能远程切换」说明。

## 已知边界

- `fn` 与 `pc-wsl` 当前没有 relay enrollment，也没有目标角色的配置档。远程切换
  角色需要先把它们接入 relay 并准备 worker/edge 两份 profile；本轮只让界面如实
  显示这个状态，不伪造可用入口。
- 主控的降级只能由其他节点经接管流程完成，因此 `home` 行不提供角色选择器。

## 验证

- `npx tsc --noEmit`
- `npx vitest run tests/agent-settings-unified-menu.test.mjs tests/file-tree-header-overlays.test.mjs tests/node-role-switch.test.mjs tests/node-takeover-eligibility.test.mjs tests/settings-page.test.mjs`
- `go test ./server/internal/api ./server/app -count=1`
- `go run ./scripts/check-upstream`