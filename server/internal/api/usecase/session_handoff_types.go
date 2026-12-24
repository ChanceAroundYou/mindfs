package usecase

import (
	"context"
	"sync"
	"time"
)

const (
	handoffMaxRecentBlocks = 200
	handoffMaxIndexEntries = 24
	handoffMaxBlockRunes   = 4000
	handoffMaxPreviewRunes = 96
	handoffQuotaNotice     = "quota exhausted: preserve the scene and supervision; ask the user to add quota or have an authorized person decide whether to switch; do not pay automatically."
)

type HandoffTrigger string

const (
	HandoffTriggerStartup HandoffTrigger = "startup"
	HandoffTriggerCompact HandoffTrigger = "compact"
	HandoffTriggerSwitch  HandoffTrigger = "switch"
)

type HandoffRole string

const (
	HandoffRoleChat   HandoffRole = "chat"
	HandoffRoleRouter HandoffRole = "router"
	HandoffRoleWorker HandoffRole = "worker"
)

type HandoffAuthority string

const (
	HandoffAuthorityAuto   HandoffAuthority = "auto"
	HandoffAuthorityUser   HandoffAuthority = "user"
	HandoffAuthorityRouter HandoffAuthority = "router"
)

type HandoffBlockedReason string

const (
	HandoffBlockedWritersUnconfirmed        HandoffBlockedReason = "writers_unconfirmed"
	HandoffBlockedQuotaExhausted            HandoffBlockedReason = "quota_exhausted"
	HandoffBlockedInspectFailed             HandoffBlockedReason = "inspection_failed"
	HandoffBlockedStopError                 HandoffBlockedReason = "stop_old_writers_failed"
	HandoffBlockedHarnessSwitchUnauthorized HandoffBlockedReason = "harness_switch_unauthorized"
)

// HandoffScope 是交接包的身份坐标：等待按 OwnerRef 逻辑责任归属，不绑定旧线程。
type HandoffScope struct {
	RootID     string
	ProjectID  string
	SessionKey string
	TaskID     string
	OwnerRef   string
}

type HandoffMessage struct {
	ID             string
	Source         string
	Body           string
	ReceivedAt     time.Time
	Processed      bool
	AttachmentRefs []string
}

type HandoffMessageResult struct {
	Available bool
	Detail    string
	Messages  []HandoffMessage
}

// HandoffMessageSource 是 2b 未处理消息接入 4c 的窄接口。
type HandoffMessageSource interface {
	ListUnprocessedMessages(ctx context.Context, scope HandoffScope) (HandoffMessageResult, error)
}

type HandoffAttachment struct {
	Path  string
	Label string
}

type HandoffAttachmentResult struct {
	Available   bool
	Detail      string
	Attachments []HandoffAttachment
}

// HandoffAttachmentSource 为 2b 消息附件引用留出的窄接口。
type HandoffAttachmentSource interface {
	ListAttachments(ctx context.Context, scope HandoffScope) (HandoffAttachmentResult, error)
}

type HandoffFact struct {
	Key    string
	Value  string
	Source string
}

type HandoffFactResult struct {
	Available bool
	Detail    string
	Facts     []HandoffFact
}

// HandoffFactSource 为 3b/3d 权威事实与决定留出的窄接口。
type HandoffFactSource interface {
	ListFacts(ctx context.Context, scope HandoffScope) (HandoffFactResult, error)
}

type HandoffWait struct {
	WaitID   string
	OwnerRef string
	RunID    string
	Status   string
	Paused   bool
	Sequence int
}

type HandoffWaitResult struct {
	Available bool
	Detail    string
	Waits     []HandoffWait
}

// HandoffWaitSource 只按逻辑责任（RootID + OwnerRef）列出等待，不按旧线程查找。
type HandoffWaitSource interface {
	ListActiveWaits(ctx context.Context, rootID, ownerRef string) (HandoffWaitResult, error)
}

type HandoffProviders struct {
	Messages    HandoffMessageSource
	Attachments HandoffAttachmentSource
	Waits       HandoffWaitSource
	Facts       HandoffFactSource
}

var (
	handoffProvidersMu sync.Mutex
	handoffProviders   = make(map[*Service]HandoffProviders)
)

// SetHandoffProviders 注入交接数据源。2b/3c 联合接线前，各调用方按窄接口独立接入。
func (s *Service) SetHandoffProviders(p HandoffProviders) {
	if s == nil {
		return
	}
	handoffProvidersMu.Lock()
	handoffProviders[s] = p
	handoffProvidersMu.Unlock()
}

func (s *Service) handoffProviders() HandoffProviders {
	if s == nil {
		return HandoffProviders{}
	}
	handoffProvidersMu.Lock()
	defer handoffProvidersMu.Unlock()
	return handoffProviders[s]
}

type HandoffFactLine struct {
	Kind string
	Text string
}

type HandoffRecentBlock struct {
	Seq                 int
	Pos                 int
	Role                string
	Text                string
	ArrivedDuringSwitch bool
}

type HandoffIndexEntry struct {
	Seq       int
	Role      string
	Blocks    int
	Preview   string
	Timestamp time.Time
}

type HandoffHistoryIndex struct {
	TotalBodyBlocks    int
	TotalBlocks        int
	LoadedBlocks       int
	SkippedBlocks      int
	ReasoningExcluded  int
	ToolBlocksExcluded int
	EarliestSeq        int
	LatestSeq          int
	Entries            []HandoffIndexEntry
	BlocksLogPath      string
	ExchangeLogPath    string
}

type HandoffAttachmentStatus struct {
	Path   string
	Label  string
	Status string
}

type HandoffMissingEvidence struct {
	Kind   string
	Detail string
}

type HandoffReadStats struct {
	Trigger             HandoffTrigger
	Incremental         bool
	CursorSeq           int
	FenceSeq            int
	TotalBodyBlocks     int
	LoadedBlocks        int
	SkippedBlocks       int
	ReasoningExcluded   int
	ToolBlocksExcluded  int
	HistoryIndexEntries int
	ExtraModelCalls     int
}

type HandoffPacket struct {
	Trigger             HandoffTrigger
	Role                HandoffRole
	Scope               HandoffScope
	Agent               string
	Generation          int64
	Facts               []HandoffFactLine
	UnprocessedMessages []HandoffMessage
	Recent              []HandoffRecentBlock
	HistoryIndex        HandoffHistoryIndex
	Attachments         []HandoffAttachmentStatus
	MissingEvidence     []HandoffMissingEvidence
	ReadStats           HandoffReadStats
}
