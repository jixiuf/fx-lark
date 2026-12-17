package bridge

import (
	"context"
	"os/exec"
	"testing"
	"time"

	"fx-lark/internal/feishu"
)

func TestNewCommandStartsNewSession(t *testing.T) {
	if _, err := exec.LookPath("fx"); err != nil {
		t.Skip("fx binary not in PATH")
	}
	b, _, fake := newTestBridge(t)
	b.rootCtx, b.cancelRoot = context.WithCancel(context.Background())
	defer func() {
		b.cancelRoot()
		b.wg.Wait()
	}()

	key := "p2p:ou_new"
	conv := b.getConversation(key)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := conv.sess.Connect(ctx); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	oldID := conv.sess.Status().SessionID
	if oldID == "" {
		t.Fatal("expected initial session id")
	}

	msg := &feishu.Message{
		MessageID:    "om_new_cmd",
		ChatType:     "p2p",
		SenderOpenID: "ou_new",
		SenderType:   "user",
		MsgType:      "text",
		Content:      `{"text":"/new"}`,
	}
	b.handleMessage(msg)

	deadline := time.Now().Add(30 * time.Second)
	var newID string
	for {
		st := conv.sess.Status()
		if st.SessionID != "" && st.SessionID != oldID {
			newID = st.SessionID
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for a new session id (old=%q current=%q)", oldID, st.SessionID)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if saved := b.store.Get(key); saved.SessionID != newID {
		t.Fatalf("state session id = %q, want %q", saved.SessionID, newID)
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		fake.mu.Lock()
		replies := fake.replies
		fake.mu.Unlock()
		if replies >= 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for /new reply")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestGroupNewWithoutMention(t *testing.T) {
	if _, err := exec.LookPath("fx"); err != nil {
		t.Skip("fx binary not in PATH")
	}
	b, _, fake := newTestBridge(t)
	b.cfg.GroupPolicy = "mention"
	b.botOpenID = "ou_bot"
	b.rootCtx, b.cancelRoot = context.WithCancel(context.Background())
	defer func() {
		b.cancelRoot()
		b.wg.Wait()
	}()

	msg := &feishu.Message{
		MessageID:    "om_group_new",
		ChatID:       "oc_group",
		ChatType:     "group",
		SenderOpenID: "ou_member",
		SenderType:   "user",
		MsgType:      "text",
		Content:      `{"text":"/new"}`,
	}
	b.handleMessage(msg)

	key := "group:oc_group"
	deadline := time.Now().Add(30 * time.Second)
	for {
		if saved := b.store.Get(key); saved.SessionID != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for group /new session")
		}
		time.Sleep(50 * time.Millisecond)
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		fake.mu.Lock()
		replies := fake.replies
		fake.mu.Unlock()
		if replies >= 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for group /new reply")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
