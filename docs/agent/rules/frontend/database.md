# 数据库与数据结构（长期规则）

> 数据归属、Schema 只增不改、惰性迁移与后端库文件回滚要求以
> [backend/data-ownership.md](../backend/data-ownership.md) 为唯一正文；本文件不再重复。

前端只保留两条契约：

- **状态合并**：服务端 SQLite 是唯一事实源，前端 state 是缓存；WS 增量按 key 合并，禁止整体替换
  （完整边界见 [data-flow.md](data-flow.md)）。
- **退役列**：旧列只标退役、不删除也不回填；前端不得依赖已退役列（如 `sessions.pinned_at`），
  读写字段以服务端当前 schema 为准。