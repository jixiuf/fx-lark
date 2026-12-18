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
	// A topic root message (thread_id set, no root_id) keys by its own
	// message_id, so replies inside the topic (root_id = this message_id)
	// share the same session.
	if got := ConversationKey(&Message{ChatType: "group", ChatID: "oc_1", MessageID: "om_t", ThreadID: "omt_t"}); got != "group:oc_1:thread:om_t" {
		t.Fatalf("topic root key = %q", got)
	}
	if got := ConversationKey(&Message{ChatType: "group", ChatID: "oc_1", ThreadID: "omt_t"}); got != "group:oc_1:thread:omt_t" {
		t.Fatalf("thread key without message id = %q", got)
	}
	if got := ConversationKey(&Message{ChatType: "group", ChatID: "oc_1", RootID: "om_r"}); got != "group:oc_1:thread:om_r" {
		t.Fatalf("root thread key = %q", got)
	}
	// A top-level group message mentioning the bot is its own potential topic.
	if got := ConversationKey(&Message{ChatType: "group", ChatID: "oc_1", MessageID: "om_1", Mentions: []Mention{{OpenID: "ou_bot"}}}); got != "group:oc_1:thread:om_1" {
		t.Fatalf("mention root key = %q", got)
	}
	if got := ConversationKey(&Message{ChatType: "group", ChatID: "oc_1", MessageID: "om_1"}); got != "group:oc_1" {
		t.Fatalf("plain group key = %q", got)
	}
	// Replies to the mention root share its session.
	if got := ConversationKey(&Message{ChatType: "group", ChatID: "oc_1", MessageID: "om_2", RootID: "om_1"}); got != "group:oc_1:thread:om_1" {
		t.Fatalf("reply to root key = %q", got)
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

func TestParseImageAndPostImages(t *testing.T) {
	m := &Message{MsgType: "image", Content: `{"image_key":"k"}`}
	text, err := ParseContent(m, "ou_bot")
	if err != nil || text != "" {
		t.Fatalf("ParseContent image = %q, %v", text, err)
	}
	if keys := ExtractImageKeys(m); len(keys) != 1 || keys[0] != "k" {
		t.Fatalf("image keys = %v", keys)
	}
	raw := `{"zh_cn":{"content":[[{"tag":"img","image_key":"k1"},{"tag":"img","image_key":"k2"},{"tag":"img","image_key":"k1"}]]}}`
	if keys := ExtractImageKeys(&Message{MsgType: "post", Content: raw}); len(keys) != 2 || keys[0] != "k1" || keys[1] != "k2" {
		t.Fatalf("post image keys = %v", keys)
	}
}

func TestParseFileAndPostFiles(t *testing.T) {
	m := &Message{MsgType: "file", Content: `{"file_key":"f1","file_name":"report.pdf"}`}
	text, err := ParseContent(m, "ou_bot")
	if err != nil || text != "" {
		t.Fatalf("ParseContent file = %q, %v", text, err)
	}
	refs := ExtractFileRefs(m)
	if len(refs) != 1 || refs[0].FileKey != "f1" || refs[0].FileName != "report.pdf" {
		t.Fatalf("file refs = %+v", refs)
	}
	raw := `{"zh_cn":{"content":[[{"tag":"file","file_key":"f2","file_name":"a.txt"},{"tag":"file","file_key":"f2","file_name":"a.txt"}]]}}`
	refs = ExtractFileRefs(&Message{MsgType: "post", Content: raw})
	if len(refs) != 1 || refs[0].FileKey != "f2" || refs[0].FileName != "a.txt" {
		t.Fatalf("post file refs = %+v", refs)
	}
}

func TestParseUnsupported(t *testing.T) {
	m := &Message{MsgType: "audio", Content: `{}`}
	if _, err := ParseContent(m, "ou_bot"); err == nil {
		t.Fatal("expected error for audio message")
	}
}
