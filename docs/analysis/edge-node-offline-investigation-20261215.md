# PC edge 节点反复掉线调查报告

- 日期：2026-12-15（调查与恢复执行至 2026-12-16 00:13）
- 节点：`pc`（Windows 边控端，`role=edge`，instance_id=pc）
- 调查方式：SSH 只读取证（PowerShell EncodedCommand）+ 本机代码核对；唯一写操作为用户批准的任务拉起（见 §5）。除该命令外，PC 上未作任何改动。
- 结论一句话：**不是 exe 闪退崩溃，而是 PC 上一族自动化 PowerShell 脚本（migrate / updater）在故障窗口内多次向计划任务发起 stop+run，把服务反复停掉；23:15 之后无人拉起，导致持续离线。**

---

## 1. 问题现象

- PC edge 节点反复掉线；用户重启其 exe 后不久又「闪退」，重复多次。
- 用户确认：12/15 23:11–23:15 期间什么都没做（没点托盘、没改监听地址、没点更新）——掉线不是用户操作触发的。
- 调查时点（12/15 23:22–23:33、12/16 00:06）edge 处于离线：无 `mindfs.exe` 进程、7332 无监听。

## 2. 对象确认

| 项 | 实测 |
|---|---|
| 程序 | `mindfs.exe` v0.5.7-5000-60-g6659c39d（dev 构建，2026-12-15 14:46 部署） |
| 路径 | `C:\Users\10178\AppData\Local\Programs\MindFS\bin\mindfs.exe` |
| 配置真值 | `%APPDATA%\MindFS\config.json`（508 字节，合法 JSON）：`control_sync.role=edge, instance_id=pc`，`addr=0.0.0.0:7332`，`update.auto_install=true` |
| 运行方式 | 计划任务 `\mindfs`（S4U/Session 0，`--internal-autostart`，Boot+Logon 触发，`IgnoreNew`，失败重启 3 次/PT1M，`IdleStop=True/PT10M`）；托盘 `\mindfs-tray`（`--desktop-tray`）；残留 `\mindfs-shell`（11/27 后从未成功，结果 -1） |
| 日志 | `%APPDATA%\MindFS\logs\mindfs.log` |

## 3. 根因结论

1. **不是崩溃**：Application 日志中 mindfs 相关 APPCRASH 为 0 条，无 WER 报告、无 mindfs 的 dump；故障轮日志尾部全是正常 200/304 请求，无 panic/shutdown 行——进程是被外力掐断的，连退出清理都没跑。
2. **是外部 stop+run**：故障窗内每轮退出均为任务调度器事件 Id 330（`stopped … as request by user "粘粘包的小电脑\小哭包"`）+ Id 201 返回码 `2147943691 (0x8007050B)`，随后同秒 Id 100/200/129 新一轮启动。手动双击 exe 重启后很快消失的现象，与「起后数秒被 `/end`」一致。
3. **发起方是脚本族**：`D:\Temp\pc-migrate-mindfs.ps1` 与 `D:\Temp\mindfs-updater.ps1`（及同窗生成的 `pc-dbg*`、`pc-finalize*`、`*notry*` 变体）。其正文含 `schtasks /end /tn mindfs`、`schtasks /run /tn mindfs`、`Stop-Process`（`Stop-Target` 等函数）。故障窗事件与脚本拉起时间严丝合缝（见 §4）。现盘 updater 的 `-VerifyOnly` 在哈希一致时本应直接退出（已证 live exe 与包内 exe SHA256 一致：`5f2928e3…baf37bb8e0`），但故障时窗口内 stop 与 VerifyOnly 拉起同秒出现，且脚本在 23:21–23:22 被改过，故障时版本与现盘未必一致——行为面责任在脚本，已确立；具体哪一次调用落刀以当时版本为准，无法由现盘文件百分百复原，不作更强主张。
4. **持续离线原因**：最后一轮 23:15:16 被停后无人再拉起（`\mindfs` 仅开机/登录触发），故一直离线至批准拉起。
5. **「多进程抢占」假设未见证据**：用户怀疑多个实例/调度方互相 stop+run。本次核查：只有一个 `\mindfs` 计划任务，`IgnoreNew`，实测单进程，7332 单监听。准确说法是 migrate/updater 脚本族在窗口内多次拉起并 stop+run，与服务本尊及托盘同窗纠缠（23:11:31 托盘 `\mindfs-tray` 同秒以 -1 结束）。

## 4. 证据链

### 4.1 故障轮存活时长

| 启动（Id 100/129） | 被停（Id 330） | 存活 |
|---|---|---|
| 23:11:41 | 23:11:50 | 9 秒 |
| 23:12:05 | 23:12:20 | 15 秒 |
| 23:14:34 | 23:15:16 | 42 秒 |

### 4.2 关键事件原文摘录（任务计划程序操作日志）

```
TEV 23:11:31 Id=330 :: Task Scheduler stopped instance "{9e3c8428-…}" of task "\mindfs" as request by user "粘粘包的小电脑\小哭包".
TEV 23:11:31 Id=201 :: … task "\mindfs" … action "C:\…\Programs\MindFS\bin\mindfs.exe" with return code 2147943691.
TEV 23:15:16 Id=330 :: Task Scheduler stopped instance "{b473df58-…}" of task "\mindfs" as request by user "粘粘包的小电脑\小哭包".
TEV 23:15:16 Id=201 :: … with return code 2147943691.
TEV 23:15:16 Id=129 :: Task Scheduler launch task "NT TASK\mindfs", instance "taskhostw.exe" with process ID 46076.
```

返回码 `2147943691 = 0x8007050B`，与任务被外部终止一致；正常运行中的任务 LastResult 为 `267014 (0x41306, SCHED_S_TASK_RUNNING)`。

### 4.3 发起命令行定位（PowerShell 操作日志 Id 4104）

任务事件只记录到用户、不记录进程名，因此翻 PowerShell 4104 的 ScriptBlock 文本定位发起方：

```
PSFULL 23:11:07 Id=4104 :: powershell -NoProfile -ExecutionPolicy Bypass -File D:\Temp\pc-migrate-mindfs.ps1
PSFULL 23:11:31 Id=4104 :: powershell -NoProfile -ExecutionPolicy Bypass -File D:\Temp\mindfs-updater.ps1 -VerifyOnly
PSFULL 23:11:49 Id=4104 :: powershell -NoProfile -ExecutionPolicy Bypass -File D:\Temp\mindfs-updater.ps1 -VerifyOnly
PSFULL 23:12:19 Id=4104 :: powershell -NoProfile -ExecutionPolicy Bypass -File D:\Temp\mindfs-updater.ps1 -VerifyOnly
PSFULL 23:13:55 … (后续 pc-dbg / pc-finalize 等变体)
```

23:11:31 那次 VerifyOnly 与同秒的 stop、托盘死亡同时发生；23:12:19 的 VerifyOnly 存续期间 23:12:20 仍发生 stop——说明真正下手的是 migrate 脚本那条线在并行运行，VerifyOnly 为同窗目击者。脚本正文核对（现盘）：

```
UPD function Stop-Target {
UPD     schtasks /end /tn mindfs *> $null
UPD         $procs | Stop-Process -Force -ErrorAction SilentlyContinue
UPD     schtasks /run /tn mindfs *> $null
```

### 4.4 已排除项

- **崩溃**：无 APPCRASH、无 WER、无 dump、日志尾正常（见 §3.1）。
- **配置损坏**：`%APPDATA%\MindFS\config.json` 合法；每轮日志含 `tunnel connected` 与 `control-sync/status 200`，链路与 token 正常。
- **资源耗尽**：RAM 31.8 GB 空闲 6.7 GB，C 盘空闲 232 GB（25%）。
- **auto_install 死循环**：每轮日志 `current=0.5.7-5000-60-g6659c39d latest=0.5.7-5000 has_update=false`，无 `auto_install.begin`；`\mindfs-update` 任务最近一次运行 12/13 10:54（结果 0），故障窗未被触发。**排除产品内自动更新为本轮原因**（其同形风险仍见 §6.4）。

## 5. 恢复与验证

- 经用户批准，于本地时间 **00:07:47** 执行 `schtasks /run /tn mindfs`（SUCCESS）。新 PID 20164，7332 监听，`/health` 返回 `{"instanceId":"pc","ok":true,"role":"edge","version":"v0.5.7-5000-60-g6659c39d"}`，版本检查 `has_update=false`。
- 10 分钟观察窗（00:07:47–00:18:33）内取样：后台轮询每 30 秒探针全程 ALIVE（T+0s 至 T+600s，同一 PID 20164，日志修改时间持续推进至 00:18:33），全程无 `STATUS=NONE`，轮询以 `SURVIVED-10MIN` 正常收口。其间 00:12:44 与 00:13:49 另有两次直连复核，同样 PID 20164、单进程、健康 200。**00:07:47 之后 Id=330 停止事件 = 0**，任务状态 `Running`，日志持续写入。对比故障轮 9/15/42 秒存活，拉起后稳定运行远超该模式。
- 数据完整性说明：观察轮询在本机后台运行、跨回合存活，完整跑满 10 分钟（21 次取样，T+0s–T+600s），无缺口。当前无任何 updater/migrate 进程在跑。

## 6. 修复与防复发建议

1. 先别再跑 23:11 那套 migrate/updater 流程；需要更新时一次只跑一个入口。
2. 脚本加单飞锁（已有同类进程就退出）+ 调用方留痕日志（时间、参数、调用方），stop 必须可追溯。
3. 给 `-VerifyOnly` 加硬保证：该分支不得走任何 `schtasks`/`Stop-Process` 路径，并打一行 no-op 日志，杜绝「校验顺手停服」。
4. 单独风险（本轮未触发，同形）：本机 `update.auto_install=true` 装在 dev 构建上，未来发 `v0.5.7-5001` 时判据会认为「有更新」，静默装回 release 并重启成环。建议 dev 构建不 arm auto_install，或 PC 上先关掉。
5. 清理遗留：`\mindfs-shell` 任务自 11/27 未成功（结果 -1），确认无用后删除，避免多入口。
6. 若再现：抓停掉前后 30 秒 PowerShell 4104 事件，发起命令行会当场现形（本次即由此定位）。

## 7. 改动范围声明

- 唯一写操作：用户批准的 `schtasks /run /tn mindfs`（00:07:47）。回滚命令为 `schtasks /end /tn mindfs`，不建议执行。
- 其余全部只读：进程/端口/任务 XML 查询、事件日志读取、日志与脚本与配置的读取（含 config 值打印，密钥类字段未读出）。未改配置、未停/删任何任务、未动 PC 上任何脚本或文件。

## 收口

根因已定位（脚本族 stop+run，非崩溃、非多实例、非用户操作），服务已恢复且观察窗内稳定。本报告供独立复核登记。
