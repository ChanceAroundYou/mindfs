# 节点登记 CLI

> Scope IDs: G-WUD（claimed 2026-12-26T16:33Z）

本地主控提供节点登记、relay 凭据签发和在线状态 CLI；凭据写入新文件，节点名称并发注册时保持唯一。保留本地回环与主控角色边界，普通分发不自动轮换凭据。`relay-enroll.sh` 使用 CLI 接入目标节点。
