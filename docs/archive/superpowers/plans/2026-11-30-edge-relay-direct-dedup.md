# edge 端 relay / direct 两路径重复渲染 project 组（2026-11-30）

> Scope IDs: G-TZ（claimed 2026-11-30T10:22Z）

## 现象与取证

- 用户截图（`.mindfs/upload/2026-11-30/image (2).png`，290×583）左栏出现两段
  `projects`，各带同一条 `irm https://claude.ai/install.ps1 | iex` 会话；两段仅颜色不同
  （第一段 `#10b981`，第二段 `#3b82f6`），文本与时间完全一致。
- 直连 `https://pc.xiaokubao.space/mindfs-win/api/sessions?multi_root=1` 只有一个
  `projects` 组；该会话只在 Windows edge 上存在。因此重复不是服务端返回两份根，而是前端
  用两个节点标识各拉了一次同一台 edge。
- 节点表里 edge 有两条通道：直连行（`url=/mindfs-win`，绿色）与 relay 行
  （`relayUrl=/relay/edge-pc`，前端默认色 `PALETTE[0]` = 蓝色）。两者指向同一实例
  （`control_sync.db: edges(instance_id=pc, relay_name=edge-pc)`）。
- 前端按节点扇出的两处关键代码：
  - `nodeIdentitySync.ts`：启动后只探测一次 `/health`；探测失败也把节点记入
    `probed`，之后即使 relay 行晚到或直连恢复也不会再学 `instanceId`。
  - `useMultiProjectSessions.ts`：组去重键是 `_nodeId::rootId`；relay/direct 两个
    节点标识即使最终落到同一台机器，也会保留两份组。
- 现有契约：不同节点的同名项目必须保留两份（`project-identity.test.mjs`）。因此不能按
  `rootId` 或显示名全局去重。

## 竞争性假设与区分

1. **身份学习一次性**：直连行启动时无 `instanceId` 且探测失败/超时；relay 行晚到，
   两行永远不合并。证据：`nodeIdentitySync.ts` 的 `probed.add` 在请求前执行，
   失败不重试；成功后 `dedupNodesByInstance` 才会合并。
2. **组身份只看节点 id**：即使节点表最终有两条别名行，组去重仍按 `_nodeId::rootId`
   保留两份。证据：`useMultiProjectSessions.ts` 的去重键与截图两色组一致。
3. （已排除）服务端重复返回根：edge `/api/sessions?multi_root=1` 只有 1 个组。
4. （已排除）React 双挂载：`AppShell.tsx` 左栏按 `!isMobile || physicalLeftOpen`
   条件挂载，同一时刻只有一个 FileTree/会话列表。

假设 1、2 都能独立造成重复；修复同时覆盖：探测失败后允许在节点表变化时重试，组去重
使用托管根的物理路径（`root_path`）作为同一项目的身份，缺路径时退回节点 id。

## 修复

1. `web/src/app/nodeIdentitySync.ts`
   - `probed` 改为带时间戳的尝试表；成功学会身份后不再探测，失败/超时允许在冷却期
     （5s）后由节点表变化再次触发。
   - 不再把自己节点当作探测目标（用 `isSelfNodeConnection`）。
2. `web/src/app/realtimeWsHandlers.ts`
   - `nodes.changed` 同步节点表后重新触发身份学习，覆盖 relay 行晚到/直连恢复。
3. `web/src/app/useMultiProjectSessions.ts`
   - 抽出 `multiProjectGroupScope(group, roots)`：优先
     `root_path`（只归一分隔符与结尾斜杠，不折大小写）+ `rootId`；没有 `root_path` 时保留
     `_nodeId::rootId`。两个别名节点指向同一物理项目时只留一份组，不同机器的同名
     项目仍分别保留。

## 验收

1. 新测试覆盖：
   - 探测失败后同一节点在冷却期外可重试，成功后 `instanceId` 写回。
   - relay/direct 两个节点 id 指向同一 `root_path` 时 scope 相同；不同 `root_path`
     的同名 `rootId` scope 不同；缺 `root_path` 时退回节点 id。
   - `nodes.changed` 路径确实调用身份学习。
2. `npm test`（web）与 `npm run typecheck` 全绿；`make check-upstream` 在登记后绿。
3. 线上 edge 当前 relay 离线，本轮不部署、不重启；截图场景的线上复跑留到部署后，
   本地以单元测试与隔离页面验证行为。