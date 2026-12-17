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

// TestLiveAskUserMCPAfterLoad verifies MCP tools remain available after a
// bridge restart restores the saved fx session via session/load.
func TestLiveAskUserMCPAfterLoad(t *testing.T) {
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
	token := "live-load"
	called := make(chan struct{}, 4)
	srv.Register(token, func(ctx context.Context, name string, args json.RawMessage) (string, error) {
		select {
		case called <- struct{}{}:
		default:
		}
		return `[{"question":"继续吗？","answer":"LOAD_OK"}]`, nil
	})

	workspace := t.TempDir()
	store, err := state.Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	// First process creates and saves a session.
	first := New("p2p:ou_load_mcp", workspace, fxBin, "auto", store, t.Logf, t.Logf)
	first.MCPURL = srv.URL(token)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	if _, err := first.Prompt(ctx, "只回复两个字：好的", nil, nil, func(string) {}); err != nil {
		t.Fatalf("first Prompt: %v", err)
	}
	sessionID := first.Status().SessionID
	first.Close()

	// Second process must load that session and still see the MCP tool.
	second := New("p2p:ou_load_mcp", workspace, fxBin, "auto", store, t.Logf, t.Logf)
	second.MCPURL = srv.URL(token)
	defer second.Close()
	if err := second.Connect(ctx); err != nil {
		t.Fatalf("second Connect: %v", err)
	}
	if got := second.Status().SessionID; got != sessionID {
		t.Fatalf("loaded session id = %q, want %q", got, sessionID)
	}
	var chunks []string
	res, err := second.Prompt(ctx, "请调用 ask_user 工具问我一个问题，题目是「继续吗？」，选项是 A 和 B；拿到返回值后只回复返回值。", nil, nil, func(delta string) {
		chunks = append(chunks, delta)
	})
	if err != nil {
		t.Fatalf("second Prompt: %v", err)
	}
	select {
	case <-called:
	default:
		t.Fatalf("ask_user MCP tool was not called after session/load; reply=%q", strings.Join(chunks, ""))
	}
	t.Logf("stopReason=%q reply=%q", res.StopReason, strings.Join(chunks, ""))
}
