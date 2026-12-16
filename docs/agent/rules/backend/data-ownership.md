# 后端数据归属与迁移（长期规则）

- **归属**：账户边界与共享实例规则以 `docs/architecture.md` #4 为唯一正文。实现上
  会话库/任务库按账户分（`MetaDir()`），上传/批注共享（`SharedMetaDir()`，不看账户）；
  主账户两者相同。改路径代码别用错解析器。
- **Schema**：只增不改 + 惰性迁移；前端 [database.md](../frontend/database.md) 只保留状态合并与退役列契约，本节是唯一正文。
  `sessions.pinned_at` 已退役只留列，不再读写——退役列只留不删是既定做法。
- **提交要求**：碰 `manager.go` / `registry.go` / SQLite schema 的改动，提交信息注明库文件与回滚方式。
- **多账户实例**：共享用同一份实例；看板/定时任务每账户一个实例，用本账户 session manager
 （调用点：`AppContext.GetSessionManager(rootID)`，`server/internal/api/appcontext_services.go`）。
