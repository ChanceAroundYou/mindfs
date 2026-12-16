# 设置页与节点管理控制台补全

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-UM、G-UN、G-UO（claimed 2026-12-02T00:14Z）

工作区：`settings-node-console`（基于 `7a00ebbe`）。验证只在隔离实例（`XDG_CONFIG_HOME` + 备用端口）进行，不改生产配置、不重启生产服务、不改生产节点表。

## 范围

1. 目录排序移回左侧边栏「3 点设置」菜单；设置页删除排序区块。
2. 发送快捷键在设置页原地编辑；排查其他设置行的同类跳转。
3. Agent 配置 / 供应商与模型 / 模型选择合并为一个入口。
4. Agent 安装与更新、节点管理移入设置页。
5. 会话体检：定位 `request timed out after 10000ms` 根因并修复；多 agent 适配；展示当前会话节点/项目/会话名/会话编号并支持一键复制；入口移到中间面板三点菜单。
6. 关于页提供各客户端版本更新入口（edge、Android 等）。
7. 节点管理补全：接管能力差异与按钮布局；relay/direct 地址编辑；主控角色胶囊；节点管理内的角色切换界面（远程切换任意节点）。

## 分组

| 组 | 内容 |
|---|---|
| G-UH | 设置页重组：排序回侧栏菜单、发送快捷键原地编辑、agent 配置合并、安装更新与节点管理移入设置页 |
| G-UI | 会话体检：长转录超时修复、多 agent 现状、会话信息与一键复制、入口移入会话菜单 |
| G-UK | 关于页多客户端版本与更新入口（各节点 + Android） |
| G-UM | 接管资格由服务端判定、主控角色胶囊、接管按钮布局与原因 |
| G-UN | relay 尾名在线改名（控制面接口 + 节点管理编辑项）、直连地址完全自由输入 |
| G-UO | 节点管理内远程切换 worker / edge，controller 选项走接管交接 |

## 验收

- 每个逻辑单元一个 Conventional Commit（中文），提交信息带 `Scope: G-X`。
- `docs/upstream-customizations.yaml` 对应组登记文件、改动、保留原因、可见症状与针对性测试。
- 针对性前端/Go 测试通过；`make check-upstream` 与 `make build-web` 绿。
- 不 push、不部署、不发布。