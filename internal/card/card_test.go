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
// between its surrounding runs; the second run streams into "content_2" and
// the stop button stays last. Failed cards collapse to one element and drop
// blocks — the error text is the message.
func TestBuildRunCardBlocks(t *testing.T) {
	blocks := []Block{{Note: "↩️ 收到新消息", Images: []string{"img_v2_a", "img_v2_b"}}}
	c := BuildRunCard(StatusRunning, "", []string{"已有正文", "补充说明"}, blocks, "p2p:ou_1", "run1", true, 50, 1)
	raw, _ := json.Marshal(c["body"].(map[string]any)["elements"].([]any))
	s := string(raw)
	for _, want := range []string{
		`"element_id":"content"`, `"content":"已有正文"`,
		`"content":"↩️ 收到新消息"`,
		`"img_key":"img_v2_a"`, `"scale_type":"fit_horizontal"`, `"img_key":"img_v2_b"`,
		`"element_id":"content_2"`, `"content":"补充说明"`,
		`"content":"停止"`,
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("elements missing %s: %s", want, s)
		}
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
