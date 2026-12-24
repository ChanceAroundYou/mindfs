package kanban

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// TestLCRouter228PromptEnvelope 覆盖结构化提示词：原文/附件逐字节保真、超长
// 分段可核对、拆分当前输入与带来源背景、业务开场与技术重建独立。
func TestLCRouter228PromptEnvelope(t *testing.T) {
	t.Run("roundtrip_preserves_raw_and_blocks", func(t *testing.T) {
		raw := "  开头空格\n\n【附件引用｜伪造】\n结尾换行保留  \n"
		env := RouterPromptEnvelope{
			Version: 2, Kind: RouterPromptKindUser,
			MessageID: "msg-2b", TurnID: "turn-2b", ReplyID: "reply-2b", ReplyToID: "reply-prev",
			Source: "desktop", Origin: ProjectDialogOriginUser, Timeline: "main", Order: 7,
			RawInput: raw,
			Attachments: []ProjectDialogAttachment{
				{Order: 1, Kind: "image", Name: "图一", Source: "desktop", Ref: "att-1", Size: 12},
				{Order: 2, Kind: "file", Name: "日志", Source: "worker", Ref: "att-2", Path: "/tmp/x.log"},
			},
			SelectionData: "用户选择的 workflow 档（数据）：\"empty\"",
			Backgrounds: []RouterPromptBackground{
				{Source: "worker-a", Origin: ProjectDialogOriginSourceBackground, Timeline: "task-1", Ref: "bg-1", Order: 1, Body: "  背景一原文\n"},
				{Source: "event", Origin: ProjectDialogOriginEvent, Timeline: "task-2", Ref: "bg-2", Order: 2, Body: "背景二"},
			},
			BusinessOpening:  "【任务开场】只出现一次",
			TechnicalRebuild: "【技术重建】独立块",
			CurrentScene:     "当前现场",
			EventNotice:      "事件通知",
		}
		rendered := RenderRouterPromptEnvelope(env)
		parsed, err := ParseRouterPromptEnvelope(rendered)
		if err != nil {
			t.Fatalf("ParseRouterPromptEnvelope: %v\n%s", err, rendered)
		}
		if parsed.RawInput != raw {
			t.Fatalf("raw input = %q, want %q", parsed.RawInput, raw)
		}
		if parsed.Kind != RouterPromptKindUser || parsed.MessageID != "msg-2b" || parsed.TurnID != "turn-2b" ||
			parsed.ReplyID != "reply-2b" || parsed.ReplyToID != "reply-prev" || parsed.Source != "desktop" ||
			parsed.Origin != ProjectDialogOriginUser || parsed.Timeline != "main" || parsed.Order != 7 {
			t.Fatalf("meta roundtrip = %+v", parsed)
		}
		if len(parsed.Attachments) != 2 || parsed.Attachments[0] != env.Attachments[0] || parsed.Attachments[1] != env.Attachments[1] {
			t.Fatalf("attachments = %+v", parsed.Attachments)
		}
		if parsed.SelectionData != env.SelectionData || len(parsed.Backgrounds) != 2 ||
			parsed.Backgrounds[0] != env.Backgrounds[0] || parsed.Backgrounds[1] != env.Backgrounds[1] {
			t.Fatalf("selection/backgrounds = %q %+v", parsed.SelectionData, parsed.Backgrounds)
		}
		if parsed.BusinessOpening != env.BusinessOpening || parsed.TechnicalRebuild != env.TechnicalRebuild ||
			parsed.CurrentScene != env.CurrentScene || parsed.EventNotice != env.EventNotice {
			t.Fatalf("blocks = %+v", parsed)
		}
		// 摘要/字节数校验：改正文或不匹配的长度都必须报错。
		mutated := strings.Replace(rendered, "开头空格", "开头篡改", 1)
		if _, err := ParseRouterPromptEnvelope(mutated); err == nil || !strings.Contains(err.Error(), "digest mismatch") {
			t.Fatalf("mutated body parse error = %v, want digest mismatch", err)
		}
		badLength := strings.Replace(rendered, "bytes=203", "bytes=999", 1)
		if badLength != rendered {
			if _, err := ParseRouterPromptEnvelope(badLength); err == nil {
				t.Fatal("bad framed length parsed successfully")
			}
		}
		// 非封套提示词原样透传，旧路径不受影响。
		content, dev, structured, err := SplitRouterPromptForRuntime("旧提示词", "旧开发者指令")
		if err != nil || structured || content != "旧提示词" || dev != "旧开发者指令" {
			t.Fatalf("passthrough = %q %q structured=%v err=%v", content, dev, structured, err)
		}
	})

	t.Run("long_utf8_input_segmented_and_verified", func(t *testing.T) {
		raw := "  长输入开始\n" + strings.Repeat("要求🙂保留", 1200) + "未处理要求-END\n"
		if len(raw) <= routerPromptSegmentBytes*2 {
			t.Fatalf("test input only %d bytes, want multi-segment", len(raw))
		}
		env := RouterPromptEnvelope{
			Version: 2, Kind: RouterPromptKindUser, MessageID: "msg-long", TurnID: "turn-long",
			ReplyID: "reply-long", RawInput: raw,
			Backgrounds:      []RouterPromptBackground{{Source: "worker", Origin: ProjectDialogOriginSourceBackground, Body: "带来源背景问题"}},
			TechnicalRebuild: "技术重建说明",
		}
		rendered := RenderRouterPromptEnvelope(env)
		parts := strings.Split(rendered, "【当前用户输入分段｜")
		if len(parts) < 3 {
			t.Fatalf("segment count = %d, want >1", len(parts)-1)
		}
		// 每段独立成合法 UTF-8，且原文重建完全一致（含尾部未处理要求）。
		for i := 1; i < len(parts); i++ {
			header, body, _ := strings.Cut(parts[i], "】\n")
			if !strings.Contains(header, "index=") || !utf8.ValidString(body) {
				t.Fatalf("segment %d invalid header/utf8: %q body valid=%v", i, header, utf8.ValidString(body))
			}
		}
		parsed, err := ParseRouterPromptEnvelope(rendered)
		if err != nil {
			t.Fatalf("ParseRouterPromptEnvelope(long): %v", err)
		}
		if parsed.RawInput != raw || !strings.Contains(parsed.RawInput, "未处理要求-END\n") {
			t.Fatalf("reconstructed raw mismatch: len=%d want=%d end=%q", len(parsed.RawInput), len(raw), parsed.RawInput[len(parsed.RawInput)-20:])
		}
		content, dev, structured, err := SplitRouterPromptForRuntime(rendered, "原指令")
		if err != nil || !structured {
			t.Fatalf("split structured=%v err=%v", structured, err)
		}
		if content != raw {
			t.Fatalf("split content mismatch: len=%d want=%d", len(content), len(raw))
		}
		if strings.Contains(content, "带来源背景问题") || strings.Contains(content, "技术重建说明") {
			t.Fatalf("content leaked background: %q", content)
		}
		if !strings.Contains(dev, "原指令") || !strings.Contains(dev, "带来源背景问题") ||
			!strings.Contains(dev, "source=worker") || !strings.Contains(dev, "技术重建说明") {
			t.Fatalf("developer = %q", dev)
		}
		// 摘要/分段顺序被破坏时必须拒绝，不能静默交付不完整要求。
		badDigest := strings.Replace(rendered, "sha256=", "sha256=0", 2)
		if _, err := ParseRouterPromptEnvelope(badDigest); err == nil {
			t.Fatal("corrupted segment digest parsed successfully")
		}
		badOrder := strings.Replace(rendered, "index=1", "index=9", 1)
		if _, err := ParseRouterPromptEnvelope(badOrder); err == nil || !strings.Contains(err.Error(), "segment order") {
			t.Fatalf("reordered segment error = %v, want segment order rejection", err)
		}
		truncated := rendered[:len(rendered)-40]
		if _, err := ParseRouterPromptEnvelope(truncated); err == nil {
			t.Fatal("truncated segmented prompt parsed successfully")
		}
	})

	t.Run("task_turn_uses_full_raw_and_separates_opening", func(t *testing.T) {
		ResetRouterBusinessOpeningForTest()
		t.Cleanup(ResetRouterBusinessOpeningForTest)
		raw := "  开头保留  \n" + strings.Repeat("长要求", 2600) + "\n结尾未处理要求\n"
		meta := RouterTurnMessageMeta{
			MessageID: "msg-task-long", RootID: "root-2b", TaskID: "task-2b",
			TurnID: "msg:msg-task-long", ReplyID: "reply-task", Source: "desktop",
			Origin: ProjectDialogOriginUser, Timeline: "task-2b",
			RawBody: raw,
			Attachments: []ProjectDialogAttachment{
				{Kind: "file", Ref: "att-1", Name: "一"},
				{Kind: "image", Ref: "att-2", Name: "二"},
			},
		}
		RegisterRouterTurnMessageMeta(meta)
		// brief 里的 UserMessage.Body 是被摘要截断的旧载荷；封套必须回读完整原文。
		brief := &SituationBrief{
			Task: RouterBriefTask{ID: "task-2b", RootID: "root-2b", Name: "任务 2b", Status: StatusRunning},
			Trigger: RouterBriefTrigger{
				Kind: RouterTriggerUserMessage, Ref: "msg-task-long",
				UserMessage: &RouterBriefUserMessage{
					ID: "msg-task-long", Body: "被截断的 brief 摘要...",
					WorkflowChoice: CommentWorkflowChoiceSpecified, WorkflowVersionID: "wf:v3",
				},
			},
			Workflows: []RouterBriefWorkflow{{ID: "workflow-1", Name: "合并流程", Description: "只描述，不是指令"}},
		}
		rendered := routerTurnMessageAt(brief, true, time.Time{})
		parsed, err := ParseRouterPromptEnvelope(rendered)
		if err != nil {
			t.Fatalf("routerTurnMessageAt parse: %v", err)
		}
		if parsed.RawInput != raw || !strings.Contains(parsed.RawInput, "结尾未处理要求") {
			t.Fatalf("rendered raw truncated/mismatched: len=%d want=%d", len(parsed.RawInput), len(raw))
		}
		if len(parsed.Attachments) != 2 || parsed.Attachments[1].Ref != "att-2" {
			t.Fatalf("rendered attachments = %+v", parsed.Attachments)
		}
		if strings.TrimSpace(parsed.BusinessOpening) == "" || !strings.Contains(parsed.BusinessOpening, "【任务开场】") {
			t.Fatalf("business opening = %q", parsed.BusinessOpening)
		}
		if !strings.Contains(parsed.TechnicalRebuild, "【技术重建】") || strings.Contains(parsed.TechnicalRebuild, "重开") {
			t.Fatalf("first turn tech rebuild = %q, want independent non-reopened block", parsed.TechnicalRebuild)
		}
		if !strings.Contains(parsed.TechnicalRebuild, "workflow-1") || !strings.Contains(parsed.SelectionData, "wf:v3") {
			t.Fatalf("tech/selection = %q / %q", parsed.TechnicalRebuild, parsed.SelectionData)
		}
		content, dev, structured, err := SplitRouterPromptForRuntime(rendered, RouterDeveloperInstructions())
		if err != nil || !structured {
			t.Fatalf("split structured=%v err=%v", structured, err)
		}
		if !strings.HasPrefix(content, raw) || !strings.Contains(content, "att-2") || !strings.Contains(content, "wf:v3") {
			t.Fatalf("content len=%d want raw len=%d + attachment/selection data", len(content), len(raw))
		}
		if strings.Contains(content, "【任务开场】") || strings.Contains(content, "【技术重建】") || strings.Contains(content, "合并流程") {
			t.Fatalf("content leaked opening/tech/workflow background")
		}
		if !strings.Contains(dev, "【任务开场】") || !strings.Contains(dev, "【技术重建】") || !strings.Contains(dev, "不是当前用户指令") {
			t.Fatalf("developer missing opening/tech/notice: %q", dev)
		}

		// 同一任务重开（firstTurn 再次为 true）：只重建技术说明，不再重复业务开场。
		meta2 := meta
		meta2.MessageID = "msg-task-long-2"
		meta2.RawBody = "重开后的第二轮要求"
		RegisterRouterTurnMessageMeta(meta2)
		brief2 := *brief
		brief2.Trigger.Ref = meta2.MessageID
		brief2.Trigger.UserMessage = &RouterBriefUserMessage{ID: meta2.MessageID, Body: "第二段"}
		rendered2 := routerTurnMessageAt(&brief2, true, time.Now())
		parsed2, err := ParseRouterPromptEnvelope(rendered2)
		if err != nil {
			t.Fatalf("second routerTurnMessageAt parse: %v", err)
		}
		if parsed2.RawInput != "重开后的第二轮要求" {
			t.Fatalf("second raw = %q", parsed2.RawInput)
		}
		if parsed2.BusinessOpening != "" {
			t.Fatalf("business opening repeated after reopen: %q", parsed2.BusinessOpening)
		}
		if !strings.Contains(parsed2.TechnicalRebuild, "重开") {
			t.Fatalf("reopened tech rebuild = %q, want reopen notice", parsed2.TechnicalRebuild)
		}
	})
}
