/**
 * root → node 归属表的唯一发布口。
 *
 * `services/net/rootNode.setRootNodeMap` 是模块级单例的真实写入；这里把它收口成
 * app 层唯一允许调用的发布函数，避免 6 个模块各自拿着完整索引直接写单例，
 * 让「谁在什么时候发布归属表」有单一可审计的位置。
 *
 * 发布的是真实索引（`managedRootByKeyRef.current`），不是 byId：byId 只保留
 * 唯一归属，同名项目在另一台节点的那份会被丢掉（见 project-identity 契约）。
 */
import { setRootNodeMap } from "../services/net/rootNode";

export function publishRootNodeMap(record: Record<string, any>): void {
  setRootNodeMap(record);
}
