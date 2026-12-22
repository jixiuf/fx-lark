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

// TestAddImages: img elements (width-fit, aspect preserved) are inserted right
// after the content element, keeping the stop button and content streaming
// intact.
func TestAddImages(t *testing.T) {
	c := BuildCard(StatusRunning, "已有正文", "", "p2p:ou_1", "run1", true, 50, 1)
	AddImages(c, []string{"img_v2_a", "img_v2_b", ""})
	body := c["body"].(map[string]any)
	elements := body["elements"].([]any)
	if len(elements) != 4 { // content + 2 images + stop button
		raw, _ := json.Marshal(elements)
		t.Fatalf("elements = %s", raw)
	}
	first, _ := elements[0].(map[string]any)
	if first["element_id"] != "content" {
		t.Fatalf("first element = %v, want content", first)
	}
	img, _ := elements[1].(map[string]any)
	if img["img_key"] != "img_v2_a" || img["scale_type"] != "fit_horizontal" || img["preview"] != true {
		t.Fatalf("img element = %v", img)
	}
	last, _ := elements[3].(map[string]any)
	if last["tag"] != "button" {
		t.Fatalf("last element = %v, want the stop button", last)
	}
	// Empty keys change nothing.
	AddImages(c, nil)
	AddImages(c, []string{""})
	if len(body["elements"].([]any)) != 4 {
		t.Fatal("empty/blank keys must not add elements")
	}
}
