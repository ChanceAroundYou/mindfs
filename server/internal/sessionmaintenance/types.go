package sessionmaintenance

// Entry 是一条待诊断的会话。运行时路径为空表示会话没有被钉在具体目录上。
type Entry struct {
	SessionKey     string
	Agent          string
	AgentSessionID string
	RuntimePath    string
	RootID         string
	ProjectName    string
	SessionName    string
}

// SessionReport 是单会话的无损诊断结果。
type SessionReport struct {
	SessionKey     string `json:"session_key"`
	Agent          string `json:"agent"`
	AgentSessionID string `json:"agent_session_id,omitempty"`
	Path           string `json:"path,omitempty"`
	Bytes          int64  `json:"bytes"`
	Lines          int    `json:"lines"`
	ImageBytes     int64  `json:"image_bytes"`
	ImageBlocks    int    `json:"image_blocks,omitempty"`
	// AttachmentBytes / AttachmentItems 只统计可救援的超长附件正文字符串，不是文件总大小。
	AttachmentBytes int64  `json:"attachment_bytes,omitempty"`
	AttachmentItems int    `json:"attachment_items,omitempty"`
	RuntimePath     string `json:"runtime_path,omitempty"`
	RuntimeMissing  bool   `json:"runtime_missing"`
	RootID          string `json:"root_id,omitempty"`
	ProjectName     string `json:"project_name,omitempty"`
	SessionName     string `json:"session_name,omitempty"`
	// ModifiedAt 是转录文件 mtime（Unix 毫秒），只读；前端用它把最近写入的会话排在前面。
	ModifiedAt  int64  `json:"modified_at,omitempty"`
	Unsupported string `json:"unsupported,omitempty"`
	Error           string `json:"error,omitempty"`
}

// Report 是跨会话汇总。清理锁不依赖具体会话，单列在 StaleLocks。
type Report struct {
	Sessions   []SessionReport `json:"sessions"`
	StaleLocks []string        `json:"stale_locks,omitempty"`
	Scanned    int             `json:"scanned"`
}

// CleanResult 是一次无损清理的结果。
type CleanResult struct {
	Path           string `json:"path"`
	RemovedImages  int    `json:"removed_images,omitempty"`
	ReclaimedBytes int64  `json:"reclaimed_bytes,omitempty"`
	BackupPath     string `json:"backup_path,omitempty"`
	Purged         bool   `json:"purged,omitempty"`
}

// LockResult 是陈旧锁清理结果。
type LockResult struct {
	Removed []string `json:"removed,omitempty"`
	Failed  []string `json:"failed,omitempty"`
}

// RescuePreview 是救援的只读预览：一句话说清将移除多少图片、压缩多少附件正文。
type RescuePreview struct {
	Path            string `json:"path"`
	Images          int    `json:"images,omitempty"`
	ImageBytes      int64  `json:"image_bytes,omitempty"`
	Attachments     int    `json:"attachments,omitempty"`
	AttachmentBytes int64  `json:"attachment_bytes,omitempty"`
	ReclaimedBytes  int64  `json:"reclaimed_bytes,omitempty"`
	// BackupPath 非空表示已有可回滚备份，前端可直接提供「恢复」入口。
	BackupPath string `json:"backup_path,omitempty"`
}

// RescueResult 是显式确认后的救援结果。ReclaimedBytes 是实际文件缩小量。
type RescueResult struct {
	Path            string `json:"path"`
	Images          int    `json:"images,omitempty"`
	ImageBytes      int64  `json:"image_bytes,omitempty"`
	Attachments     int    `json:"attachments,omitempty"`
	AttachmentBytes int64  `json:"attachment_bytes,omitempty"`
	ReclaimedBytes  int64  `json:"reclaimed_bytes,omitempty"`
	BackupPath      string `json:"backup_path,omitempty"`
}

// RestoreResult 是从最近一份 .bak 还原的结果。
type RestoreResult struct {
	Path          string `json:"path"`
	BackupPath    string `json:"backup_path"`
	RestoredBytes int64  `json:"restored_bytes,omitempty"`
}
