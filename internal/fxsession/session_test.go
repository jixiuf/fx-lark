package fxsession

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"fx-lark/internal/state"
)

func TestPromptBlocksIncludeFileResources(t *testing.T) {
	blocks := promptBlocks("请读取文件", []Image{{MimeType: "image/png", Data: "aGk="}}, []File{{
		Name:     "note.txt",
		Path:     "/tmp/note.txt",
		MIMEType: "text/plain",
		Text:     "hello from file",
	}})
	if len(blocks) != 3 {
		t.Fatalf("blocks = %#v", blocks)
	}
	resource, ok := blocks[2].(map[string]any)["resource"].(map[string]any)
	if !ok {
		t.Fatalf("resource block = %#v", blocks[2])
	}
	if resource["uri"] != "file:///tmp/note.txt" || resource["text"] != "hello from file" || resource["mimeType"] != "text/plain" {
		t.Fatalf("resource = %#v", resource)
	}
	if blocks[1].(map[string]any)["type"] != "image" {
		t.Fatalf("image block = %#v", blocks[1])
	}
}

func TestConnectCreatesAndResetsSession(t *testing.T) {
	fxBin, err := exec.LookPath("fx")
	if err != nil {
		t.Skip("fx binary not in PATH")
	}
	workspace := t.TempDir()
	storePath := filepath.Join(t.TempDir(), "state.json")
	store, err := state.Open(storePath)
	if err != nil {
		t.Fatal(err)
	}
	sess := New("p2p:ou_test", workspace, fxBin, "auto", store, t.Logf, t.Logf)
	defer sess.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if err := sess.Connect(ctx); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	st := sess.Status()
	if st.SessionID == "" {
		t.Fatal("expected a session id after Connect")
	}
	if saved := store.Get("p2p:ou_test"); saved.SessionID != st.SessionID {
		t.Fatalf("state session id = %q, want %q", saved.SessionID, st.SessionID)
	}
	if _, err := os.Stat(storePath); err != nil {
		t.Fatalf("state file not written: %v", err)
	}

	sess.Reset(ctx)
	if got := store.Get("p2p:ou_test").SessionID; got != "" {
		t.Fatalf("session id after Reset = %q", got)
	}
	if err := sess.Connect(ctx); err != nil {
		t.Fatalf("Connect after Reset: %v", err)
	}
	if sess.Status().SessionID == "" {
		t.Fatal("expected a new session id after Reset")
	}
}
