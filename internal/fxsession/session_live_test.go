package fxsession

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fx-lark/internal/state"
)

// TestLivePrompt runs a real model turn through `fx acp`. It is opt-in because
// it uses the machine's configured model credentials.
func TestLivePrompt(t *testing.T) {
	if os.Getenv("FX_LARK_LIVE_TEST") != "1" {
		t.Skip("set FX_LARK_LIVE_TEST=1 to run a live fx model turn")
	}
	fxBin, err := exec.LookPath("fx")
	if err != nil {
		t.Skip("fx binary not in PATH")
	}
	store, err := state.Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	sess := New("p2p:ou_live", t.TempDir(), fxBin, "auto", store, t.Logf, t.Logf)
	defer sess.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	var chunks []string
	res, err := sess.Prompt(ctx, "只回复两个字：好的", func(delta string) {
		chunks = append(chunks, delta)
	})
	if err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	text := strings.Join(chunks, "")
	t.Logf("stopReason=%q text=%q chunks=%d", res.StopReason, text, len(chunks))
	if res.StopReason != "end_turn" {
		t.Fatalf("stopReason = %q", res.StopReason)
	}
	if strings.TrimSpace(text) == "" {
		t.Fatal("expected streamed assistant text")
	}
	if sess.Status().SessionID != res.SessionID {
		t.Fatalf("session id mismatch: %q vs %q", sess.Status().SessionID, res.SessionID)
	}
}
