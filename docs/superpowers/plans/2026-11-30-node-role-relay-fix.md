# 节点管理页角色与 relay 身份修复

> Scope IDs: G-UA（claimed 2026-11-30T11:40Z）

修复主控面板里的三个现象：`pc-wsl` 错误继承 `pc` edge 的 relay 通道、主控/edge/worker 角色胶囊消失、真正的 `pc` edge 行被同 instanceId 合并吞掉。relay 地址由节点身份自动推导，不作为可编辑字段。

范围：前端节点表保留并归一 `role`，角色徽标回退到节点表角色；前后端按「instanceId + role」合并节点行，避免 worker 吸收 edge relay；relay 名称缺省取节点名。

验收：针对性 Go/前端测试通过，`make check-upstream` 绿，不部署、不重启节点。
