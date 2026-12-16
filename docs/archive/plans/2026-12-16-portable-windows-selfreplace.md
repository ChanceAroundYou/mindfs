# Windows 便携布局的自替换（replaceFile 删不掉正在运行的自己）

> Scope IDs: G-WSY（claimed 2026-12-16T04:17Z）

> 计划性质：本轮一次性修复，不是长期执行计划。

## 问题

`server/internal/update/install.go` 的 `replaceFile` 顺序是「写 `dst.tmp` → `os.Remove(dst)` →
`os.Rename(tmp, dst)`」。Windows 上中间那步删不掉**正在运行的映像**，于是便携布局的自替换
在最后一步失败，`canAutoUpdate()` 却早已返回 true —— 不提前报错，只在最后一步崩。

安装布局不受影响：`isInstallerAsset` 命中后走 `stageInstallerUpdate`，替换发生在
`mindfs-update` 计划任务的进程之外。所以 pc / hasee 这类装好的节点撞不上；只有把 exe
放在非 `bin` 目录下当便携版跑才会撞上（发布产物里的 `.zip` 正是这种跑法）。

## 改法

回退成**错误驱动**，不按 `runtime.GOOS` 分支：`os.Remove(dst)` 失败时先把旧文件改名挪走
（Windows 允许改名正在运行的映像），再把已经写完的 `tmp` 改名到原路径。

为什么不按 GOOS 分支：按平台分支的回退在 Linux 上永远不会被执行，等于没有测试覆盖；
改成错误驱动后回退分支在任何平台都可触发，而 Linux 上 `os.Remove` 对普通文件恒成功，
回退自然不进。回退失败时把两个错误一起报出来，不吞掉原因。

改名挪走这招仓库早就在用：`scripts/deploy-win.sh` 的 PowerShell 分支就是 `Move-Item`
把旧的挪走；2026-12-16 在 pc 上实测过「改名正在运行的 exe 可行、原地覆盖被拒」。
残留的 `.old` 由下次 `replaceFile` 开头的清理带走。

## 验收

- 单测钉住回退分支被走到、最终字节正确、`.tmp` 不残留、`.old` 下次被清。
- **真护栏在 Windows 上**：用带 G-ZY、内嵌公钥、标旧版本号的便携二进制跑 `-update`
  指内网镜像，确认 exe 真被换掉且与本机构建逐字节相同。单测只能证明分支走到，
  证明不了 Windows 的锁语义。

## 验收结果（2026-12-16）

- 改前在 pc 上复现：便携二进制走到自替换就失败，留下 `mindfs.exe.tmp`；但 `.tmp` 的
  sha256 已与镜像产物相同，证明下载 → 验签 → sha256 → 解压全通，只卡在最后改名。
- 改后同一条路径通过：exe 被换掉，sha256 `fbe64c11…3037` 与本机构建一致，
  `.tmp` 不残留、`mindfs.exe.old` 留一份，`web` / `agents.json` 一并落地，
  pc 的线上安装目录全程未被碰。
- 单测做了变异验证：把 `install.go` 回退到 HEAD，两条回退用例转红；恢复即绿。
- 2026-12-16 12:25 经 `deploy-win.sh` 包通道把 pc 升到 `v0.5.7-5000-96-g876a9aac`
  （含本修复与 G-ZY）。exe sha256 `9a016958…9cd0` 三方一致，health 报同一版本，
  PID 7084。**config 未改**，`update` 段仍只有 `auto_install`，所以 pc 仍打 GitHub。
- hasee 同批升到 `v0.5.7-5000-97-ge989e378`，exe sha256 `f2783d73…2621`，PID 40888。
  两台字节不同只因 `VERSION` 进了 `-X main.version` ldflags。
- 两台都还打 GitHub；切镜像是另一步，且镜像指针已前移到正式发布 `v0.5.7-6000`
  （见 DEPLOY_HISTORY 同日条目）。