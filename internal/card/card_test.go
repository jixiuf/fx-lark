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
