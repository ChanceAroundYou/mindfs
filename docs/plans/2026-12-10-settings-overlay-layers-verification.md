# 设置页浮层层级与后台终端遮挡 · 验证证据

- 修复提交：`000cffe2` — `fix(web): 设置页弹窗与后台终端不再被整页浮层遮挡 (Scope: G-XG)`
- 合并提交：`c66e5bc0` — `Merge branch 'task-181'`
- 验证时间：2026-12-10 12:01 +08:00
- 工作区：`/home/xiaokubao/projects/mindfs`；验证前 `git status --short` 为空。
- 证据提交：本文件与两份原始日志所在提交（已登记在 `G-XG` 的 `files` 中）。

## 门禁结果

| # | 命令 | 结果 | 关键计数 / 输出 |
|---|---|---|---|
| 1 | `cd web && npm test` | 通过（exit 0） | Test Files：**354 passed / 5 skipped（359）**；Tests：**1321 passed / 6 skipped（1327）**；0 个 `FAIL`；耗时 146.07s |
| 2 | `.venv/bin/python -m pytest e2e/test_settings_overlay_layers.py -v -p no:cacheprovider` | 通过（exit 0） | **3 passed**，耗时 106.13s；三条用例见下表 |

完整原始输出（未删减）：

- 单测：`docs/plans/verification-logs/2026-12-10-settings-overlay-layers/npm-test.txt`
- e2e：`docs/plans/verification-logs/2026-12-10-settings-overlay-layers/e2e-settings-overlay-layers.txt`

## e2e 双视口与后台终端判定

日志原文：

```text
e2e/test_settings_overlay_layers.py::test_settings_confirm_dialog_is_above_settings[desktop] PASSED [ 33%]
e2e/test_settings_overlay_layers.py::test_settings_confirm_dialog_is_above_settings[mobile]  PASSED [ 66%]
e2e/test_settings_overlay_layers.py::test_agent_install_closes_settings                       PASSED [100%]
======================== 3 passed in 106.13s (0:01:46) =========================
```

| 用例 | 视口 | 钉住什么 |
|---|---|---|
| `test_settings_confirm_dialog_is_above_settings[desktop]` | 1440×900 | 设置页打开时，账户删除确认框的 Cancel 按钮通过 Playwright 真实命中（trial click），弹窗可点到 |
| `test_settings_confirm_dialog_is_above_settings[mobile]` | 390×844 | 同上，移动端设置页与确认框层级同样成立 |
| `test_agent_install_closes_settings` | 1440×900 | 点击 Install/Update 并成功派发 `command` 帧后，`.settings-page-overlay` detach，后台终端抽屉遮罩可见 |

## 验收项 ①：安装/更新 Agent 后设置页收起、终端不再被遮挡

代码链路（未改动，位于 `000cffe2`）：

1. `web/src/components/file/useAgentLifecycleActions.ts:11,19,22` — 无命令 / 失败返回 `false`，命令派发成功返回 `true`。
2. `web/src/components/settings/AgentSettingsSection.tsx:31-36` — `runAgentLifecycleCommand` 的 Promise 结果为 `true` 时执行 `if (started) onClose?.()`，即收起设置页。
3. 收起后终端抽屉（SessionSheet，`position: fixed; inset: 0; z-index: 1000`）露出；抽屉在 app 壳内，本来就不可能压过 body 上的整页设置页，所以只能靠主动收起。

可核查测试：

| 层级 | 文件 | 运行证据 |
|---|---|---|
| 单测 | `web/tests/overlay-layers.test.mjs:53`（`agent 安装/更新派发成功后收起设置页，露出后台终端`） | 全量 `npm test` 中通过，见日志第 467 行 `✓ tests/overlay-layers.test.mjs (3 tests)`；该用例断言 `return true` / `return false` 分支与 `if (started) onClose?.()` |
| e2e | `e2e/test_settings_overlay_layers.py:143`（`test_agent_install_closes_settings`） | 通过。用例用 `page.route_web_socket` 拦掉真实 `command` 帧（避免真的执行安装），点击 Install/Update 后断言：设置页 `.settings-page-overlay` detached（第 183 行）、拦截到的 command 帧 ≥ 1（第 184 行）、存在 `fixed inset:0 z-index:1000 pointer-events:auto` 的终端抽屉遮罩（第 187-194 行） |

## 复现命令

```bash
cd /home/xiaokubao/projects/mindfs/web
npm test

cd /home/xiaokubao/projects/mindfs
.venv/bin/python -m pytest e2e/test_settings_overlay_layers.py -v -p no:cacheprovider
```

注意：e2e 使用隔离实例（临时 `XDG_CONFIG_HOME` + 随机端口 + 本机构建产物），不触碰线上 `127.0.0.1:7331`；`test_agent_install_closes_settings` 已在 WebSocket 层拦掉真实的安装 / 更新命令。