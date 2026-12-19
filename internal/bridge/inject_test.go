package bridge

import (
	"context"
	"io"
	"log"
	"path/filepath"
	"testing"
	"time"

	"fx-lark/internal/config"
	"fx-lark/internal/feishu"
	"fx-lark/internal/state"
)

func TestInjectUserPrompt(t *testing.T) {
	apiSrv, _ := startFakeFeishu(t)
	dir := t.TempDir()
	store, err := state.Open(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set("group:oc_x:thread:om_r", state.Conversation{TopicRootID: "om_r", SessionID: "s0"}); err != nil {
		t.Fatal(err)
	}
	// A nonexistent fx binary makes the injected turn fail fast, which still
	// counts as a completed turn for WaitTurns.
	cfg := &config.Config{
		Workspace:          dir,
		QuestionTimeoutSec: 60,
		ReactEmoji:         "none",
		FXBin:              filepath.Join(dir, "no-such-fx"),
		Skills:             "all",
		MCP:                "none",
		Admins:             []string{"ou_admin"},
		AppName:            "default",
		Apps: map[string]config.AppConfig{
			"default": {StatePath: filepath.Join(dir, "state.json")},
		},
	}
	fc := feishu.NewClient("app", "secret", apiSrv.URL)
	b := New(cfg, fc, store, log.New(io.Discard, "", 0))
	if err := b.InitErr(); err != nil {
		t.Fatal(err)
	}
	b.UseContext(context.Background())

	msg := &feishu.Message{
		MessageID:    "om_r",
		ChatID:       "oc_x",
		ChatType:     "group",
		RootID:       "om_r",
		SenderOpenID: "ou_admin",
		MsgType:      "text",
	}
	base := b.CompletedTurns("group:oc_x:thread:om_r")
	key, err := b.InjectUserPrompt(msg, "补充说明")
	if err != nil {
		t.Fatal(err)
	}
	if key != "group:oc_x:thread:om_r" {
		t.Fatalf("key = %q", key)
	}
	if b.CompletedTurns(key) != base {
		t.Fatal("turn must not complete before the worker picks it up")
	}
	if !b.WaitTurns(key, base, 10*time.Second) {
		t.Fatal("WaitTurns timed out")
	}
	if b.CompletedTurns(key) != base+1 {
		t.Fatalf("turns = %d", b.CompletedTurns(key))
	}

	// Repeated injection into the same anchor is not deduplicated.
	msg2 := &feishu.Message{MessageID: "om_r", ChatID: "oc_x", ChatType: "group", RootID: "om_r", SenderOpenID: "ou_admin", MsgType: "text"}
	if _, err := b.InjectUserPrompt(msg2, "再来一条"); err != nil {
		t.Fatal(err)
	}
	if !b.WaitTurns(key, base+1, 10*time.Second) {
		t.Fatal("second injection did not complete")
	}
	if b.CompletedTurns(key) != base+2 {
		t.Fatalf("turns after second injection = %d", b.CompletedTurns(key))
	}

	b.cancelRoot()
	b.wg.Wait()
}
