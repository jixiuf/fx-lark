package fxsession

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fx-lark/internal/mcphttp"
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
	res, err := sess.Prompt(ctx, "只回复两个字：好的", nil, nil, func(delta string) {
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

// TestLiveAskUserMCP checks that fx sees and calls the loopback MCP ask_user
// tool supplied by the bridge.
func TestLiveAskUserMCP(t *testing.T) {
	if os.Getenv("FX_LARK_LIVE_TEST") != "1" {
		t.Skip("set FX_LARK_LIVE_TEST=1 to run a live fx model turn")
	}
	fxBin, err := exec.LookPath("fx")
	if err != nil {
		t.Skip("fx binary not in PATH")
	}
	srv, err := mcphttp.New()
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	token := "live-test"
	called := make(chan struct{})
	var once bool
	srv.Register(token, func(ctx context.Context, name string, args json.RawMessage) (string, error) {
		if !once {
			once = true
			close(called)
		}
		return `[{"question":"继续吗？","answer":"选 A"}]`, nil
	})

	store, err := state.Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	sess := New("p2p:ou_live_mcp", t.TempDir(), fxBin, "auto", store, t.Logf, t.Logf)
	sess.MCPURL = srv.URL(token)
	defer sess.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	var chunks []string
	res, err := sess.Prompt(ctx, "请调用 ask_user 工具问我一个问题，题目是「继续吗？」，选项是 A 和 B；拿到工具返回值后只回复这个返回值。", nil, nil, func(delta string) {
		chunks = append(chunks, delta)
	})
	if err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	select {
	case <-called:
	default:
		t.Fatalf("ask_user MCP tool was not called; reply=%q", strings.Join(chunks, ""))
	}
	t.Logf("stopReason=%q reply=%q", res.StopReason, strings.Join(chunks, ""))
	if res.StopReason != "end_turn" {
		t.Fatalf("stopReason = %q", res.StopReason)
	}
}
