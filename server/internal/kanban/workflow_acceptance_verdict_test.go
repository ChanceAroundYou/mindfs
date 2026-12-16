package kanban

import (
	"strings"
	"testing"
)

// 复核回来判了 fail，验收项文案必须跟着改。
//
// evidence_class=independent_verification 求值时无条件置为不通过、文案写「等待独立
// 复核结论」。那句话只在「复核还没回来」时成立。结论回来仍显示「等待」，用户看到的
// 提示既像还在处理、又像永久卡死 —— 本机 live 库 20 条阻塞报告里这类项 34 条，
// 是「莫名其妙拦住」里数量最多的一类。
func TestVerifierFailRewritesWaitingAcceptanceDetail(t *testing.T) {
	report := CompletionReport{
		AcceptanceNeedsVerification: true,
		Items: []CompletionItemStatus{
			{Source: "acceptance", EvidenceClass: string(AcceptanceIndependentVerification), Detail: "等待独立复核结论"},
			{Source: "acceptance", EvidenceClass: string(AcceptanceArtifact), Pass: true, Detail: "产物存在"},
		},
	}
	out := markAcceptanceVerdict(report, verifierVerdictDetail("失败", []string{"row_count 对不上"}))
	item := out.Items[0]
	if item.Pass {
		t.Fatal("a failed verdict must not pass the acceptance item")
	}
	if !strings.Contains(item.Detail, "失败") || !strings.Contains(item.Detail, "row_count 对不上") {
		t.Fatalf("detail = %q, want the verdict and its findings", item.Detail)
	}
	if strings.Contains(item.Detail, "等待") {
		t.Fatalf("detail still says 等待: %q", item.Detail)
	}
	// 非复核项不受影响。
	if out.Items[1].Detail != "产物存在" {
		t.Fatalf("artifact item rewritten: %q", out.Items[1].Detail)
	}
}

func TestMarkAcceptanceVerdictIsNoOpWithoutPendingVerification(t *testing.T) {
	report := CompletionReport{Items: []CompletionItemStatus{
		{Source: "acceptance", EvidenceClass: string(AcceptanceIndependentVerification), Pass: true, Detail: "独立复核通过"},
	}}
	out := markAcceptanceVerdict(report, verifierVerdictDetail("失败", nil))
	if !out.Items[0].Pass || out.Items[0].Detail != "独立复核通过" {
		t.Fatalf("already-passed item was rewritten: %+v", out.Items[0])
	}
}
