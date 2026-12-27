package types

import "testing"

func TestMessageTextCorrectInterleaved(t *testing.T) {
	var m MessageText
	m.Append(MessageChunk{ItemID: "a", Content: "甲错"})
	m.Append(MessageChunk{Content: "工具"})
	m.Append(MessageChunk{ItemID: "a", Content: "误尾"})
	m.Append(MessageChunk{ItemID: "b", Content: "甲错误尾"})
	before := m.String()
	f, ok := m.Correct(MessageCorrection{ItemID: "a", Previous: "甲错误尾", Content: "甲好尾"})
	if !ok || m.String() != "甲好工具尾甲错误尾" {
		t.Fatalf("correct = %q %v", m.String(), ok)
	}
	if got := f(len("甲错")); got != len("甲好") {
		t.Fatalf("tool offset = %d", got)
	}
	if got := f(len(before)); got != len(m.String()) {
		t.Fatalf("end offset = %d", got)
	}
	if _, ok = m.Correct(MessageCorrection{ItemID: "a", Previous: "wrong", Content: "x"}); ok {
		t.Fatal("accepted stale correction")
	}
	if _, ok = m.Correct(MessageCorrection{ItemID: "a", Previous: "甲好尾", Content: ""}); !ok || m.String() != "工具甲错误尾" {
		t.Fatalf("empty correction = %q %v", m.String(), ok)
	}
}

func TestMessageTextEmptyCorrectionAndRegrowth(t *testing.T) {
	var m MessageText
	m.Append(MessageChunk{ItemID: "x", Content: "中"})
	m.Append(MessageChunk{Content: "工具"})
	m.Append(MessageChunk{ItemID: "x", Content: "文"})
	if _, ok := m.Correct(MessageCorrection{ItemID: "x", Previous: "中文", Content: ""}); !ok || m.String() != "工具" {
		t.Fatalf("empty: %q %v", m.String(), ok)
	}
	if _, ok := m.Correct(MessageCorrection{ItemID: "x", Previous: "", Content: "新"}); !ok || m.String() != "新工具" {
		t.Fatalf("regrow: %q %v", m.String(), ok)
	}
	m.Append(MessageChunk{ItemID: "x", Content: " "})
	m.Append(MessageChunk{ItemID: "x", Content: "新"})
	if m.String() != "新工具 新" {
		t.Fatalf("append: %q", m.String())
	}
}
