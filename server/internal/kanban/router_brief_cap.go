package kanban

// brief 的体积裁剪与文本截断。单独成文件是为了守住 500 行硬线：裁剪顺序与
// 24 KiB 硬上限属于同一条策略，改动时一起看。

import (
	"encoding/json"
	"fmt"
	"strings"
)

// routerEventBriefUserMessageTrimLimit 是 brief 超 24 KiB 时原始留言正文的收缩目标。
const routerEventBriefUserMessageTrimLimit = 2000

// capSituationBrief 按「先砍 workflows，再砍 recent_activities，再砍 excerpt」
// 的顺序把 brief 压到上限内。24KB 是硬上限，宁可少信息也不撑爆上下文。
func capSituationBrief(brief *SituationBrief) *SituationBrief {
	if brief == nil {
		return nil
	}
	if briefSize(brief) <= routerBriefMaxBytes {
		return brief
	}
	brief.Workflows = nil
	if briefSize(brief) <= routerBriefMaxBytes {
		return brief
	}
	// 事件 brief 的补充顺序：证据节点条数先收缩，再丢最近活动，然后缩节点摘要，
	// 再缩用户原始要求，最后缩未验证项。任何证据裁剪都要置 Evidence.Truncated。
	if trimRouterEventNodes(brief, routerEventBriefKeptNodes) {
		if briefSize(brief) <= routerBriefMaxBytes {
			return brief
		}
	}
	for len(brief.RecentActivities) > 0 && briefSize(brief) > routerBriefMaxBytes {
		brief.RecentActivities = brief.RecentActivities[1:]
	}
	for i := range brief.RecentActivities {
		if briefSize(brief) <= routerBriefMaxBytes {
			break
		}
		brief.RecentActivities[i].BodyExcerpt = truncateRouterText(brief.RecentActivities[i].BodyExcerpt, 200)
	}
	// 节点卡片在活动之后、用人话的其它段之前压：先缩摘要，再缩条数（省略数
	// 记进 node_cards_truncated，读的人要知道有几张没看见）。
	if trimRouterBriefNodeCards(brief) && briefSize(brief) <= routerBriefMaxBytes {
		return brief
	}
	if trimRouterBriefNodeCardCount(brief, routerBriefNodeTrimmedLimit) && briefSize(brief) <= routerBriefMaxBytes {
		return brief
	}
	trimRouterCompletion(brief)
	trimRouterEventExcerpts(brief)
	if brief.Trigger.UserMessage != nil && briefSize(brief) > routerBriefMaxBytes {
		brief.Trigger.UserMessage.Body = truncateRouterText(brief.Trigger.UserMessage.Body, routerEventBriefUserMessageTrimLimit)
	}
	trimRouterEventUnverified(brief)
	trimRouterEventExcerpt(brief)
	// 节点会话进度是可丢弃级：前面都压完还超上限，先摘进度（带在途工具的
	// 节点排最后摘——长跑可见性正是这批信息最值钱的场景）。
	detachNodeProgress(brief)
	return brief
}

// trimRouterBriefNodeCards 把节点卡片摘要压到短档；返回是否有裁剪。
func trimRouterBriefNodeCards(brief *SituationBrief) bool {
	if brief == nil || brief.LatestRun == nil {
		return false
	}
	trimmed := false
	for i := range brief.LatestRun.Nodes {
		card := &brief.LatestRun.Nodes[i]
		if len(card.Summary) > routerBriefNodeShortExcerpt {
			card.Summary = truncateRouterText(card.Summary, routerBriefNodeShortExcerpt)
			trimmed = true
		}
	}
	return trimmed
}

// trimRouterBriefNodeCardCount 只保留前 keep 张卡片，其余计入省略数。
func trimRouterBriefNodeCardCount(brief *SituationBrief, keep int) bool {
	if brief == nil || brief.LatestRun == nil || len(brief.LatestRun.Nodes) <= keep {
		return false
	}
	brief.LatestRun.NodeCardsTruncated += len(brief.LatestRun.Nodes) - keep
	brief.LatestRun.Nodes = brief.LatestRun.Nodes[:keep]
	return true
}

// trimRouterCompletion 把证据清单压到 8 条：缺口再多也不该挤掉 brief 的其它段，
// 被裁掉的项在系统行里仍然完整可读。
func trimRouterCompletion(brief *SituationBrief) bool {
	if brief == nil || brief.Completion == nil || len(brief.Completion.Items) <= 8 {
		return false
	}
	brief.Completion.Items = brief.Completion.Items[:8]
	brief.Completion.Truncated = true
	return true
}

// trimRouterEventNodes 把证据节点收缩到 keep 条并累计被省略数；返回是否有裁剪。
func trimRouterEventNodes(brief *SituationBrief, keep int) bool {
	if brief == nil || brief.Event == nil || brief.Evidence == nil || len(brief.Evidence.Nodes) <= keep {
		return false
	}
	omitted := len(brief.Evidence.Nodes) - keep
	brief.Evidence.Nodes = brief.Evidence.Nodes[:keep]
	brief.Evidence.OmittedNodes += omitted
	brief.Evidence.Truncated = true
	return true
}

// trimRouterEventExcerpts 把节点摘要压到 200 字节；返回是否有裁剪。
func trimRouterEventExcerpts(brief *SituationBrief) bool {
	if brief == nil || brief.Event == nil || brief.Evidence == nil {
		return false
	}
	trimmed := false
	for i := range brief.Evidence.Nodes {
		node := &brief.Evidence.Nodes[i]
		if len(node.OutputExcerpt) > 200 {
			node.OutputExcerpt = truncateRouterText(node.OutputExcerpt, 200)
			trimmed = true
		}
		if len(node.ErrorExcerpt) > 200 {
			node.ErrorExcerpt = truncateRouterText(node.ErrorExcerpt, 200)
			trimmed = true
		}
	}
	if trimmed {
		brief.Evidence.Truncated = true
	}
	return trimmed
}

// trimRouterEventUnverified 把未验证项压到 5 条；返回是否有裁剪。最后一条固定
// 换成「还有 N 条」的标记：证据不全必须能看出来，不能裁成恰好 5 条就装完整。
func trimRouterEventUnverified(brief *SituationBrief) bool {
	if brief == nil || brief.Event == nil || brief.Evidence == nil ||
		len(brief.Evidence.Unverified) <= routerEventBriefKeptUnverifd {
		return false
	}
	items := brief.Evidence.Unverified
	kept := append([]string(nil), items[:routerEventBriefKeptUnverifd-1]...)
	brief.Evidence.Unverified = append(kept,
		fmt.Sprintf("… and %d more unverified items", len(items)-(routerEventBriefKeptUnverifd-1)))
	brief.Evidence.Truncated = true
	return true
}

// trimRouterEventExcerpt 是最后一级退让：其它段都压过仍超 24 KiB 时，把事件摘录
// 在末尾逐次对半截断并置 ExcerptTruncated=true，让 Router 知道要读会话全文。
func trimRouterEventExcerpt(brief *SituationBrief) bool {
	if brief == nil || brief.Event == nil || brief.Event.Excerpt == "" ||
		briefSize(brief) <= routerBriefMaxBytes {
		return false
	}
	runes := []rune(brief.Event.Excerpt)
	for len(runes) > 0 && briefSize(brief) > routerBriefMaxBytes {
		runes = runes[:len(runes)/2]
		if len(runes) == 0 {
			brief.Event.Excerpt = ""
			break
		}
		brief.Event.Excerpt = string(runes) + "…"
	}
	brief.Event.ExcerptTruncated = true
	return true
}

// truncateRouterRunes 按字符数截断（中文按字计，而不是按 UTF-8 字节），末尾补 "…"。
func truncateRouterRunes(text string, limit int) string {
	text = strings.TrimSpace(text)
	if limit <= 0 {
		return text
	}
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	if limit == 1 {
		return "…"
	}
	return string(runes[:limit-1]) + "…"
}

// truncateRouterRunesAndBytes 同时受字符数与 UTF-8 字节数约束；截断时只在末尾
// 补 "…" 并返回 true，绝不在中间挖空或插入省略标记。
func truncateRouterRunesAndBytes(text string, maxRunes, maxBytes int) (string, bool) {
	trimmed := strings.TrimSpace(text)
	runes := []rune(trimmed)
	if (maxRunes <= 0 || len(runes) <= maxRunes) && (maxBytes <= 0 || len(trimmed) <= maxBytes) {
		return trimmed, false
	}
	if maxRunes > 0 && len(runes) > maxRunes-1 {
		runes = runes[:maxRunes-1]
	}
	if maxBytes > 0 {
		limit := maxBytes - len("…")
		if limit < 0 {
			limit = 0
		}
		total, end := 0, 0
		for i, r := range runes {
			n := len(string(r))
			if total+n > limit {
				break
			}
			total += n
			end = i + 1
		}
		runes = runes[:end]
	}
	return string(runes) + "…", true
}

func briefSize(brief *SituationBrief) int {
	raw, err := json.Marshal(brief)
	if err != nil {
		return 0
	}
	return len(raw)
}
