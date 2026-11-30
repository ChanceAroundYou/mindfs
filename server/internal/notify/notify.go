package notify

import (
	"fmt"
	"net/url"
	"strings"
)

type Payload struct {
	Type               string         `json:"type"`
	Title              string         `json:"title"`
	Body               string         `json:"body,omitempty"`
	Tag                string         `json:"tag,omitempty"`
	URL                string         `json:"url,omitempty"`
	Icon               string         `json:"icon,omitempty"`
	Badge              string         `json:"badge,omitempty"`
	Renotify           bool           `json:"renotify,omitempty"`
	RequireInteraction bool           `json:"requireInteraction,omitempty"`
	Data               map[string]any `json:"data,omitempty"`
}

type SessionNotification struct {
	Type         string
	RootID       string
	RootTitle    string
	SessionKey   string
	SessionTitle string
	Summary      string
	EventID      string
	// TaskSession 为真时提问标题用「任务需要你回答」而非「会话需要你回答」。
	// 这一轮的结束仍按「会话完成」提醒；看板任务的终态另有「任务完成」。
	TaskSession bool
}

type ScheduledNotification struct {
	RootID     string
	RootTitle  string
	TaskID     string
	TaskName   string
	SessionKey string
	Summary    string
	Error      string
	Success    bool
	EventID    string
}

func BuildSessionPayload(in SessionNotification) Payload {
	kind := strings.TrimSpace(in.Type)
	if kind == "" {
		kind = "session.done"
	}
	status := "会话完成"
	if kind == "session.ask_user" {
		status = "会话需要你回答"
		if in.TaskSession {
			status = "任务需要你回答"
		}
	}
	// 标题不再带项目（root）前缀：用户要的是「哪条会话 · 什么状态」，
	// 项目名在通知栏里只是重复的标识，还会混进 mindfs 之类的字样。
	sessionTitle := firstNonEmpty(in.SessionTitle, "会话")
	title := fmt.Sprintf("%s · %s", sessionTitle, status)
	body := PlainText(in.Summary, BodyMaxRunes)
	tag := fmt.Sprintf("mindfs:%s:%s:%s", kind, in.RootID, in.SessionKey)
	eventID := firstNonEmpty(in.EventID, tag)
	if kind == "session.done" {
		tag = fmt.Sprintf("mindfs:%s:%s:%s:%s", kind, in.RootID, in.SessionKey, eventID)
	}
	return Payload{
		Type:               kind,
		Title:              title,
		Body:               body,
		Tag:                tag,
		URL:                sessionURL(in.RootID, in.SessionKey),
		Icon:               "./pwa-192.png",
		Badge:              "./pwa-192.png",
		Renotify:           kind == "session.ask_user" || kind == "session.done",
		RequireInteraction: kind == "session.ask_user",
		Data: map[string]any{
			"type":       kind,
			"rootId":     in.RootID,
			"sessionKey": in.SessionKey,
			"eventId":    eventID,
		},
	}
}

// TaskNotification 是看板任务进入终态时的对外提醒。它与会话回合分开，
// 因为任务卡的状态变化才是用户关心的「任务完成」，不是某条执行会话回了最后一句。
type TaskNotification struct {
	RootID     string
	TaskID     string
	TaskTitle  string
	SessionKey string
	Status     string
	Summary    string
	EventID    string
}

// BuildTaskPayload 把任务终态变成桌面/Web Push 载荷。状态只认 success/fail/cancelled，
// 其他值由调用方过滤，这里兜底返回空 Type 让上层不发送。
func BuildTaskPayload(in TaskNotification) Payload {
	kind := ""
	status := ""
	switch strings.TrimSpace(in.Status) {
	case "success":
		kind, status = "task.done", "任务完成"
	case "fail":
		kind, status = "task.failed", "任务失败"
	case "cancelled":
		kind, status = "task.cancelled", "任务已取消"
	default:
		return Payload{}
	}
	taskTitle := firstNonEmpty(in.TaskTitle, "未命名任务")
	body := PlainText(in.Summary, BodyMaxRunes)
	if body == "" {
		body = taskTitle
	}
	tag := fmt.Sprintf("mindfs:%s:%s:%s", kind, in.RootID, in.TaskID)
	eventID := firstNonEmpty(in.EventID, tag)
	return Payload{
		Type:               kind,
		Title:              taskTitle + " · " + status,
		Body:               body,
		Tag:                tag,
		URL:                sessionURL(in.RootID, in.SessionKey),
		Icon:               "./pwa-192.png",
		Badge:              "./pwa-192.png",
		Renotify:           true,
		RequireInteraction: kind != "task.done",
		Data: map[string]any{
			"type":    kind,
			"rootId":  in.RootID,
			"taskId":  in.TaskID,
			"eventId": eventID,
		},
	}
}

func BuildScheduledPayload(in ScheduledNotification) Payload {
	status := "定时任务完成"
	kind := "scheduled.done"
	body := strings.TrimSpace(in.Summary)
	renotify := false
	if !in.Success {
		status = "定时任务失败"
		kind = "scheduled.failed"
		body = strings.TrimSpace(in.Error)
		renotify = true
	}
	taskName := firstNonEmpty(in.TaskName, "未命名任务")
	if body == "" {
		body = taskName
	} else {
		body = taskName + ": " + body
	}
	tag := fmt.Sprintf("mindfs:%s:%s:%s", kind, in.RootID, in.TaskID)
	return Payload{
		Type:               kind,
		Title:              status,
		Body:               PlainText(body, BodyMaxRunes),
		Tag:                tag,
		URL:                sessionURL(in.RootID, in.SessionKey),
		Icon:               "./pwa-192.png",
		Badge:              "./pwa-192.png",
		Renotify:           renotify,
		RequireInteraction: !in.Success,
		Data: map[string]any{
			"type":       kind,
			"rootId":     in.RootID,
			"sessionKey": in.SessionKey,
			"taskId":     in.TaskID,
			"eventId":    firstNonEmpty(in.EventID, tag),
		},
	}
}

func EventID(payload Payload) string {
	if payload.Data != nil {
		if value, ok := payload.Data["eventId"].(string); ok && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return strings.TrimSpace(payload.Tag)
}

func sessionURL(rootID, sessionKey string) string {
	params := make([]string, 0, 2)
	if strings.TrimSpace(rootID) != "" {
		params = append(params, "root="+url.QueryEscape(rootID))
	}
	if strings.TrimSpace(sessionKey) != "" {
		params = append(params, "session="+url.QueryEscape(sessionKey))
	}
	if len(params) == 0 {
		return "./"
	}
	return "./?" + strings.Join(params, "&")
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func truncateRunes(value string, max int) string {
	value = strings.TrimSpace(value)
	if max <= 0 || value == "" {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= max {
		return value
	}
	return "..." + string(runes[len(runes)-max:])
}
