package proxy

import (
	"encoding/json"
	"testing"
)

const switchedThreadBody = `{"model":"gpt-6","store":false,"input":[` +
	`{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]},` +
	`{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"OmalbG91ZA=="},` +
	`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}` +
	`]}`

func TestStripEncryptedReasoningInput(t *testing.T) {
	tests := []struct {
		name        string
		body        string
		wantRemoved int
		wantChanged bool
		// wantBody is checked verbatim when wantChanged is true.
		wantBody string
	}{
		{
			name:        "drops encrypted reasoning item and keeps the rest",
			body:        switchedThreadBody,
			wantRemoved: 1,
			wantChanged: true,
			wantBody: `{"model":"gpt-6","store":false,"input":[` +
				`{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]},` +
				`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}` +
				`]}`,
		},
		{
			name:        "keeps reasoning without encrypted content",
			wantRemoved: 0,
			wantChanged: false,
			body:        `{"input":[{"type":"reasoning","id":"rs_1","summary":[]}]}`,
		},
		{
			name:        "keeps empty encrypted content",
			wantRemoved: 0,
			wantChanged: false,
			body:        `{"input":[{"type":"reasoning","id":"rs_1","encrypted_content":""}]}`,
		},
		{
			// 2026-11-25 放宽判据后：非 reasoning 条目上的顶层密文同样不可解密，
			// 必须删掉。这条目的只剩 type，删完没有任何可读载荷，整条丢弃。
			// （旧实现只认 reasoning 条目，于是 `amsg_…` 这类密文原样发给新供应商 → 400。）
			name:        "drops a non-reasoning item that carries only ciphertext",
			wantRemoved: 1,
			wantChanged: true,
			body:        `{"input":[{"type":"message","encrypted_content":"abc"}]}`,
			wantBody:    `{"input":[]}`,
		},
		{
			name:        "keeps visible payload and drops only the ciphertext member",
			wantRemoved: 1,
			wantChanged: true,
			body:        `{"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}],"encrypted_content":"abc"}]}`,
			wantBody:    `{"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`,
		},
		{
			// 实测形态（wsl rollout 普查 798 例）：agent_message 的 content[] 里
			// input_text 与 encrypted_content 并列，400 点名的正是这种条目的 id。
			name:        "drops ciphertext inside agent_message content and keeps input_text",
			wantRemoved: 1,
			wantChanged: true,
			body: `{"input":[{"type":"agent_message","id":"amsg_1","author":"/root","recipient":"/root/p",` +
				`"content":[{"type":"input_text","text":"Message Type: NEW_TASK"},` +
				`{"type":"encrypted_content","encrypted_content":"SeCrEt"}],` +
				`"internal_chat_message_metadata_passthrough":{"turn_id":"t1"}}]}`,
			wantBody: `{"input":[{"type":"agent_message","id":"amsg_1","author":"/root","recipient":"/root/p",` +
				`"content":[{"type":"input_text","text":"Message Type: NEW_TASK"}],` +
				`"internal_chat_message_metadata_passthrough":{"turn_id":"t1"}}]}`,
		},
		{
			name:        "drops an item whose content held nothing but ciphertext",
			wantRemoved: 1,
			wantChanged: true,
			body:        `{"input":[{"type":"agent_message","id":"amsg_2","content":[{"type":"encrypted_content","encrypted_content":"x"}]}]}`,
			wantBody:    `{"input":[]}`,
		},
		{
			// guardian_history / replacement_history 里混着可见 message 与密文项：
			// 只丢密文项，可见项与 summary 字段逐字节保留。
			name:        "prunes ciphertext entries from compacted histories",
			wantRemoved: 2,
			wantChanged: true,
			body: `{"input":[{"type":"compacted","summary":"kept",` +
				`"guardian_history":[` +
				`{"type":"message","id":"m1","role":"user","content":[{"type":"input_text","text":"hi"}]},` +
				`{"type":"reasoning","id":"rs_9","encrypted_content":"OmalbG91ZA=="}],` +
				`"replacement_history":[` +
				`{"type":"message","id":"m2","role":"assistant","content":[{"type":"output_text","text":"ok"}]},` +
				`{"type":"compaction","id":"cmp_1","encrypted_content":"zzz"}]}]}`,
			wantBody: `{"input":[{"type":"compacted","summary":"kept",` +
				`"guardian_history":[` +
				`{"type":"message","id":"m1","role":"user","content":[{"type":"input_text","text":"hi"}]}],` +
				`"replacement_history":[` +
				`{"type":"message","id":"m2","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}]}`,
		},
		{
			name:        "keeps an unknown item shape untouched when nothing is ciphertext",
			wantRemoved: 0,
			wantChanged: false,
			body:        `{"input":[{"type":"future_thing","blob":{"deep":[1,2,3]}}]}`,
		},
		{
			// encrypted_content 也可能是工具 schema 之类的对象值，不是密文。
			// 只删非空字符串，对象原样保留（否则会误删工具定义）。
			name:        "keeps a non-string encrypted_content value",
			wantRemoved: 0,
			wantChanged: false,
			body:        `{"input":[{"type":"tool","name":"x","encrypted_content":{"type":"object","properties":{"a":{"type":"string"}}}}]}`,
		},
		{
			// 判据只看成员名，可见文本里出现同名字样不能被当成密文。
			name:        "keeps the literal member name inside visible text",
			wantRemoved: 0,
			wantChanged: false,
			body:        `{"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"encrypted_content is a field name"}]}]}`,
		},
		{
			// compacted 的 guardian_history 里也会混进 agent_message（多智能体）。
			// 只删它 content[] 里的密文元素，input_text 与同级顺序保持原样。
			name:        "prunes ciphertext from an agent_message inside compacted history",
			wantRemoved: 1,
			wantChanged: true,
			body: `{"input":[{"type":"compacted","summary":"kept","guardian_history":[` +
				`{"type":"agent_message","id":"amsg_9","content":[` +
				`{"type":"input_text","text":"hi"},` +
				`{"type":"encrypted_content","encrypted_content":"Q"}]}]}]}`,
			wantBody: `{"input":[{"type":"compacted","summary":"kept","guardian_history":[` +
				`{"type":"agent_message","id":"amsg_9","content":[` +
				`{"type":"input_text","text":"hi"}]}]}]}`,
		},
		{
			name:        "keeps a string input untouched",
			wantRemoved: 0,
			wantChanged: false,
			body:        `{"input":"plain string"}`,
		},
		{
			name:        "keeps a body without input untouched",
			wantRemoved: 0,
			wantChanged: false,
			body:        `{"model":"gpt-6"}`,
		},
		{
			name:        "keeps malformed json untouched",
			wantRemoved: 0,
			wantChanged: false,
			body:        `{"input":[`,
		},
		{
			name: "drops every encrypted reasoning item",
			body: `{"input":[` +
				`{"type":"reasoning","encrypted_content":"a"},` +
				`{"type":"message","role":"user"},` +
				`{"type":"reasoning","encrypted_content":"b"}` +
				`]}`,
			wantRemoved: 2,
			wantChanged: true,
			wantBody:    `{"input":[{"type":"message","role":"user"}]}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, removed, changed := stripEncryptedReasoningInput([]byte(tt.body))
			if removed != tt.wantRemoved || changed != tt.wantChanged {
				t.Fatalf("removed=%d changed=%v, want removed=%d changed=%v (body=%s)",
					removed, changed, tt.wantRemoved, tt.wantChanged, got)
			}
			if tt.wantChanged && string(got) != tt.wantBody {
				t.Fatalf("body = %s, want %s", got, tt.wantBody)
			}
			if !tt.wantChanged && string(got) != tt.body {
				t.Fatalf("unchanged body rewritten: %s", got)
			}
			if tt.wantChanged && !json.Valid(got) {
				t.Fatalf("rewritten body is not valid json: %s", got)
			}
		})
	}
}

// Stripping is driven by the member name, not by item shape, so it also
// catches carriers no rollout census has seen yet. It must still leave
// readable content and unknown-but-harmless members alone.
func TestStripEncryptedReasoningInputUnknownShapes(t *testing.T) {
	tests := []struct {
		name        string
		body        string
		wantRemoved int
		wantChanged bool
		wantBody    string
	}{
		{
			name:        "removes ciphertext under an unknown member",
			body:        `{"input":[{"type":"agent_message","id":"a","proprietary":{"encrypted_content":"x"},"content":[{"type":"input_text","text":"hi"}]}]}`,
			wantRemoved: 1,
			wantChanged: true,
			wantBody:    `{"input":[{"type":"agent_message","id":"a","content":[{"type":"input_text","text":"hi"}]}]}`,
		},
		{
			name:        "drops an item left with only bookkeeping",
			body:        `{"input":[{"type":"agent_message","id":"a","proprietary":{"encrypted_content":"x"}}]}`,
			wantRemoved: 1,
			wantChanged: true,
			wantBody:    `{"input":[]}`,
		},
		{
			name:        "is a no-op when nothing is ciphertext",
			body:        `{"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`,
			wantRemoved: 0,
			wantChanged: false,
		},
		{
			name:        "keeps malformed json untouched",
			body:        `{"input":[`,
			wantRemoved: 0,
			wantChanged: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, removed, changed := stripEncryptedReasoningInput([]byte(tt.body))
			if removed != tt.wantRemoved || changed != tt.wantChanged {
				t.Fatalf("removed=%d changed=%v, want %d/%v (body=%s)", removed, changed, tt.wantRemoved, tt.wantChanged, got)
			}
			if tt.wantChanged {
				if string(got) != tt.wantBody {
					t.Fatalf("body = %s, want %s", got, tt.wantBody)
				}
				if !json.Valid(got) {
					t.Fatalf("rewritten body is not valid json: %s", got)
				}
			} else if string(got) != tt.body {
				t.Fatalf("unchanged body rewritten: %s", got)
			}
		})
	}
}

func TestProviderSwitchMarkerSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	first, err := NewServerWithLiveCompact(LiveCompactConfig{ArchiveDir: dir})
	if err != nil {
		t.Fatalf("first server: %v", err)
	}
	first.MarkProviderSwitch("thread-persisted")
	if !first.providerSwitchedThread("thread-persisted") {
		t.Fatalf("marker not visible on the live server")
	}
	first.Close()

	second, err := NewServerWithLiveCompact(LiveCompactConfig{ArchiveDir: dir})
	if err != nil {
		t.Fatalf("second server: %v", err)
	}
	defer second.Close()
	if !second.providerSwitchedThread("thread-persisted") {
		t.Fatalf("marker lost across restart")
	}
	if second.providerSwitchedThread("thread-other") {
		t.Fatalf("unrelated thread reported as switched")
	}
}

// 范围化剥离：快照里记录的旧密文删掉，切换后新 provider 产生的密文保留。
func TestStripEncryptedInputScoped(t *testing.T) {
	body := `{"input":[` +
		`{"type":"reasoning","id":"rs_old","encrypted_content":"OLD"},` +
		`{"type":"agent_message","id":"amsg_new","content":[` +
		`{"type":"input_text","text":"hi"},` +
		`{"type":"encrypted_content","encrypted_content":"NEW"}]}` +
		`]}`
	allowed := map[string]struct{}{fingerprintCiphertext("OLD"): {}}
	got, removed, changed, found := stripEncryptedInput([]byte(body), allowed)
	if !changed || removed != 1 {
		t.Fatalf("changed=%v removed=%d, want true/1 (%s)", changed, removed, got)
	}
	if len(found) != 1 {
		t.Fatalf("found = %v, want only the stripped value", found)
	}
	if _, ok := found[fingerprintCiphertext("OLD")]; !ok {
		t.Fatalf("found = %v, want the OLD fingerprint", found)
	}
	want := `{"input":[{"type":"agent_message","id":"amsg_new","content":[` +
		`{"type":"input_text","text":"hi"},` +
		`{"type":"encrypted_content","encrypted_content":"NEW"}]}]}`
	if string(got) != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
	if !json.Valid(got) {
		t.Fatalf("rewritten body is not valid json: %s", got)
	}

	// 无范围模式（首个切换请求 / 400 兜底）仍然全剥。
	if _, removedAll, changedAll, _ := stripEncryptedInput([]byte(body), nil); !changedAll || removedAll != 2 {
		t.Fatalf("unscoped removed=%d changed=%v, want 2/true", removedAll, changedAll)
	}
}
