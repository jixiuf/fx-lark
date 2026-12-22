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

// TestBuildRunCardBlocks: a block (receipt note + width-fit images) sits
// between its surrounding runs, wrapped in a light-grey column so user input
// reads distinctly; the second run streams into "content_2" and the stop
// button stays last. Failed cards collapse to one element and drop blocks —
// the error text is the message.
func TestBuildRunCardBlocks(t *testing.T) {
	blocks := []Block{{Note: "↩️ 收到新消息", Images: []string{"img_v2_a", "img_v2_b"}}}
	c := BuildRunCard(StatusRunning, "", []string{"已有正文", "补充说明"}, blocks, "p2p:ou_1", "run1", true, 50, 1)
	elements := c["body"].(map[string]any)["elements"].([]any)
	if len(elements) != 4 { // content + block column_set + content_2 + stop button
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
	inner, _ := json.Marshal(column["elements"].([]any))
	for _, want := range []string{
		`"content":"↩️ 收到新消息"`, `"img_key":"img_v2_a"`,
		`"scale_type":"fit_horizontal"`, `"compact_width":true`, `"img_key":"img_v2_b"`,
	} {
		if !strings.Contains(string(inner), want) {
			t.Fatalf("column elements missing %s: %s", want, inner)
		}
	}
	if last := elements[3].(map[string]any); last["tag"] != "button" {
		t.Fatalf("last element = %v, want the stop button", last)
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
