// Package projectref 承载 Project Router 的稳定项目引用类型。
//
// 类型归属 controlsync（项目身份域）；单独成子包是为了让 kanban 的设备库归属存储
// 能复用同一个 ProjectRef 类型，而不引入 kanban -> controlsync -> kanban 的导入环。
// controlsync.ProjectRef 是它的类型别名，两边是完全相同的类型。
package projectref

// ProjectRef 是交给下游核对的稳定项目引用，带根实例与修订号；它不是访问许可。
type ProjectRef struct {
	ProjectID    string `json:"project_id"`
	NodeID       string `json:"node_id"`
	RootID       string `json:"root_id"`
	RootInstance string `json:"root_instance"`
	Revision     int64  `json:"revision"`
}
