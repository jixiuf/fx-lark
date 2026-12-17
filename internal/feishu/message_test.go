package feishu

import (
	"strings"
	"testing"
)

func TestConversationKey(t *testing.T) {
	if got := ConversationKey(&Message{ChatType: "p2p", SenderOpenID: "ou_1"}); got != "p2p:ou_1" {
		t.Fatalf("p2p key = %q", got)
	}
	if got := ConversationKey(&Message{ChatType: "group", ChatID: "oc_1"}); got != "group:oc_1" {
		t.Fatalf("group key = %q", got)
	}
	if got := ConversationKey(&Message{ChatType: "group", ChatID: "oc_1", ThreadID: "om_t"}); got != "group:oc_1:thread:om_t" {
		t.Fatalf("thread key = %q", got)
	}
	if got := ConversationKey(&Message{ChatType: "group", ChatID: "oc_1", RootID: "om_r"}); got != "group:oc_1:thread:om_r" {
		t.Fatalf("root thread key = %q", got)
	}
}

func TestIsMentioned(t *testing.T) {
	m := &Message{Mentions: []Mention{{OpenID: "ou_bot"}}}
	if !m.IsMentioned("ou_bot") {
		t.Fatal("expected mention match by open id")
	}
	if m.IsMentioned("ou_other") {
		t.Fatal("unexpected mention match")
	}
	m2 := &Message{Mentions: []Mention{{MentionedType: "bot"}}}
	if !m2.IsMentioned("") {
		t.Fatal("expected fallback bot mention match")
	}
}

func TestParseTextStripsMentions(t *testing.T) {
	m := &Message{MsgType: "text", Content: `{"text":"@_user_1 帮我看看 @_user_2 这个"}`}
	text, err := ParseContent(m, "ou_bot")
	if err != nil {
		t.Fatal(err)
	}
	if text != "帮我看看  这个" && text != "帮我看看 这个" {
		if !strings.Contains(text, "帮我看看") || strings.Contains(text, "@_user") {
			t.Fatalf("unexpected text %q", text)
		}
	}
}

func TestParsePost(t *testing.T) {
	raw := `{"zh_cn":{"title":"标题","content":[[{"tag":"text","text":"你好 "},{"tag":"at","user_id":"u","name":"机器人"}],[{"tag":"img","image_key":"k"}]]}}`
	m := &Message{MsgType: "post", Content: raw}
	text, err := ParseContent(m, "ou_bot")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "标题") || !strings.Contains(text, "你好") || !strings.Contains(text, "[图片]") {
		t.Fatalf("unexpected post text %q", text)
	}
}

func TestParseUnsupported(t *testing.T) {
	m := &Message{MsgType: "image", Content: `{"image_key":"k"}`}
	if _, err := ParseContent(m, "ou_bot"); err == nil {
		t.Fatal("expected error for image message")
	}
}
