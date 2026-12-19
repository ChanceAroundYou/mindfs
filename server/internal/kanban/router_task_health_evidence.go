package kanban

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"
	"time"
)

type taskHealthEvidenceReply struct {
	ActivityID  string `json:"activity_id"`
	SessionKey  string `json:"session_key"`
	CreatedAt   string `json:"created_at"`
	LastOutput  string `json:"last_output"`
	OutputKnown bool   `json:"output_known"`
}

type taskHealthEvidence struct {
	Status              string                    `json:"status"`
	SessionLive         bool                      `json:"session_live"`
	OpenNodes           bool                      `json:"open_nodes"`
	HeartbeatActivityID string                    `json:"heartbeat_activity_id"`
	HeartbeatRunID      string                    `json:"heartbeat_run_id"`
	HeartbeatSessionKey string                    `json:"heartbeat_session_key"`
	HeartbeatStartedAt  string                    `json:"heartbeat_started_at"`
	LastReportAt        string                    `json:"last_report_at"`
	Replies             []taskHealthEvidenceReply `json:"replies"`
}

func routerHealthEvidenceTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// taskHealthEvidenceFingerprint 概括巡检已见到的全部输入证据。它不含 Now 与
// 巡检自身的时间戳，这样同一现场在 30 分钟锚点推进后仍得到相同指纹。
func taskHealthEvidenceFingerprint(in taskHealthInput) string {
	replies := append([]taskHealthReply(nil), in.Replies...)
	sort.Slice(replies, func(i, j int) bool {
		if replies[i].ActivityID != replies[j].ActivityID {
			return replies[i].ActivityID < replies[j].ActivityID
		}
		if replies[i].SessionKey != replies[j].SessionKey {
			return replies[i].SessionKey < replies[j].SessionKey
		}
		return replies[i].CreatedAt.Before(replies[j].CreatedAt)
	})
	evidence := taskHealthEvidence{
		Status:       strings.TrimSpace(in.Status),
		SessionLive:  in.SessionLive,
		OpenNodes:    in.OpenNodes,
		LastReportAt: routerHealthEvidenceTime(in.LastReportAt),
		Replies:      make([]taskHealthEvidenceReply, 0, len(replies)),
	}
	if in.Heartbeat != nil {
		evidence.HeartbeatActivityID = in.Heartbeat.ActivityID
		evidence.HeartbeatRunID = in.Heartbeat.RunID
		evidence.HeartbeatSessionKey = in.Heartbeat.SessionKey
		evidence.HeartbeatStartedAt = routerHealthEvidenceTime(in.Heartbeat.StartedAt)
	}
	for _, reply := range replies {
		evidence.Replies = append(evidence.Replies, taskHealthEvidenceReply{
			ActivityID: reply.ActivityID, SessionKey: reply.SessionKey,
			CreatedAt:   routerHealthEvidenceTime(reply.CreatedAt),
			LastOutput:  routerHealthEvidenceTime(reply.LastOutput),
			OutputKnown: reply.OutputKnown,
		})
	}
	raw, err := json.Marshal(evidence)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func routerHeartbeatEvidenceFingerprint(payloadJSON string) string {
	if strings.TrimSpace(payloadJSON) == "" {
		return ""
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(payloadJSON), &payload); err != nil {
		return ""
	}
	fingerprint, _ := payload["evidence_fingerprint"].(string)
	return strings.TrimSpace(fingerprint)
}

// taskHealthHeartbeatReady 在锚点到期后还要确保证据真的变了：没有新回复输出、
// 状态或水位变化时不重复唤醒 Router。
func taskHealthHeartbeatReady(in taskHealthInput) bool {
	anchor := heartbeatAnchor(in)
	if anchor.IsZero() || in.Now.Sub(anchor) < taskHealthHeartbeatAfter {
		return false
	}
	if fingerprint := strings.TrimSpace(in.LastHeartbeatEvidence); fingerprint != "" {
		return fingerprint != taskHealthEvidenceFingerprint(in)
	}
	return true
}
