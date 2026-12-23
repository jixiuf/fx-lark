package card

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRunningStreamingCardHasStopButtonAndStreamingMode(t *testing.T) {
	c := BuildCard(StatusRunning, "", "", "p2p:ou_1", "run1", true, 50, 1)
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if !strings.Contains(s, `"streaming_mode":true`) {
		t.Fatalf("streaming_mode missing: %s", s)
	}
	if !strings.Contains(s, `"content":"停止"`) {
		t.Fatalf("stop button missing: %s", s)
	}
	if !strings.Contains(s, `"content":"正在回复…"`) {
		t.Fatalf("waiting text missing: %s", s)
	}
}

func TestDoneCardTitleAndContent(t *testing.T) {
	c := BuildCard(StatusDone, "回答正文", "", "k", "r", false, 50, 1)
	raw, _ := json.Marshal(c)
	s := string(raw)
	if !strings.Contains(s, `"content":"回复"`) || !strings.Contains(s, `"content":"回答正文"`) {
		t.Fatalf("unexpected done card: %s", s)
	}
	if strings.Contains(s, `"streaming_mode":true`) {
		t.Fatalf("done card should not stream: %s", s)
	}
}

// TestBuildRunCardBlocks: a block sits between its surrounding runs as one
// light-grey column holding the receipt note and body; the second run renders
// into "content_2" and the stop button stays last. Failed cards collapse to
// one element and drop blocks — the error text is the message.
func TestBuildRunCardBlocks(t *testing.T) {
	blocks := []Block{{Note: "↩️ 收到新消息", Body: "看这个报错", Size: "heading-1"}}
	c := BuildRunCard(StatusRunning, "", []string{"已有正文", "补充说明"}, blocks, "p2p:ou_1", "run1", true, 50, 1)
	elements := c["body"].(map[string]any)["elements"].([]any)
	if len(elements) != 4 { // content + grey column + content_2 + stop button
		raw, _ := json.Marshal(elements)
		t.Fatalf("elements = %s", raw)
	}
	if first := elements[0].(map[string]any); first["element_id"] != "content" {
		t.Fatalf("first element = %v, want content", first)
	}
	set := elements[1].(map[string]any)
	if set["tag"] != "column_set" {
		t.Fatalf("block element tag = %v, want column_set", set["tag"])
	}
	column := set["columns"].([]any)[0].(map[string]any)
	if column["background_style"] != "grey" {
		t.Fatalf("column background = %v, want grey", column["background_style"])
	}
	inner := column["elements"].([]any)
	note, _ := inner[0].(map[string]any)
	body, _ := inner[1].(map[string]any)
	if note["content"] != "↩️ 收到新消息" || note["text_size"] != "heading-1" {
		t.Fatalf("note element = %v", note)
	}
	if body["content"] != "看这个报错" {
		t.Fatalf("body element = %v", body)
	}
	if _, has := body["text_size"]; has {
		t.Fatalf("body must keep the default size: %v", body)
	}
	if el := elements[2].(map[string]any); el["element_id"] != "content_2" {
		t.Fatalf("element[2] = %v, want content_2", el)
	}
	if last := elements[3].(map[string]any); last["tag"] != "button" {
		t.Fatalf("last element = %v, want the stop button", last)
	}

	// A block without a note or body renders nothing.
	c = BuildRunCard(StatusRunning, "", []string{"正文"}, []Block{{}}, "p2p:ou_1", "run1", true, 50, 1)
	if n := len(c["body"].(map[string]any)["elements"].([]any)); n != 2 {
		t.Fatalf("empty block must not add elements, got %d", n)
	}

	// Failed cards drop the block layout and lead with the error note.
	c = BuildRunCard(StatusFailed, "处理失败：boom", []string{"第一段", "第二段"}, blocks, "", "run1", false, 50, 1)
	els := c["body"].(map[string]any)["elements"].([]any)
	if len(els) != 1 {
		raw, _ := json.Marshal(els)
		t.Fatalf("failed card elements = %s", raw)
	}
	if m := els[0].(map[string]any); !strings.Contains(m["content"].(string), "处理失败：boom") || !strings.Contains(m["content"].(string), "第一段") {
		t.Fatalf("failed card content = %v", m["content"])
	}
}
