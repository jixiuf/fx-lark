package bridge

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fx-lark/internal/config"
	"fx-lark/internal/feishu"
	"fx-lark/internal/state"
)

// gateBridge builds a bridge whose bot is ou_bot in a mention-policy group
// with ou_alice as admin, and a per-test state dir so replymodes.toml is
// isolated. The bridge is built with the config fully in place, because the
// reply-mode store is opened during New.
func gateBridge(t *testing.T) (*Bridge, *fakeFeishu) {
	t.Helper()
	apiSrv, fake := startFakeFeishu(t)
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	store, err := state.Open(statePath)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Workspace:          t.TempDir(),
		QuestionTimeoutSec: 60,
		ReactEmoji:         "none",
		FXBin:              "fx",
		GroupPolicy:        "mention",
		Admins:             []string{"ou_alice"},
		AppName:            "default",
		Apps: map[string]config.AppConfig{
			"default": {AppID: "cli_default", AppSecret: "sec", StatePath: statePath},
		},
	}
	fc := feishu.NewClient("app", "secret", apiSrv.URL)
	b := New(cfg, fc, store, log.New(io.Discard, "", 0))
	if b.initErr != nil {
		t.Fatal(b.initErr)
	}
	if _, err := b.ensureQuestionServer(); err != nil {
		t.Fatal(err)
	}
	b.botOpenID = "ou_bot"
	b.rootCtx, b.cancelRoot = context.WithCancel(context.Background())
	t.Cleanup(func() {
		b.cancelRoot()
		b.wg.Wait()
	})
	return b, fake
}

func replyCount(fake *fakeFeishu) int {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return fake.replies
}

func waitReplyCount(t *testing.T, fake *fakeFeishu, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if replyCount(fake) >= want {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d replies, got %d", want, replyCount(fake))
}

func engagedTopic(b *Bridge, key string) {
	if err := b.store.Set(key, state.Conversation{SessionID: "s1", TopicRootID: "om_root"}); err != nil {
		panic(err)
	}
}

func groupMsg(id, senderType, senderOpenID string, mentions []feishu.Mention, text string) *feishu.Message {
	content, _ := json.Marshal(map[string]string{"text": text})
	return &feishu.Message{
		MessageID:    id,
		ChatID:       "oc_g",
		ChatType:     "group",
		ThreadID:     "omt_t",
		RootID:       "om_root",
		SenderType:   senderType,
		SenderOpenID: senderOpenID,
		MsgType:      "text",
		Content:      string(content),
		Mentions:     mentions,
	}
}

// TestReplyGateIgnoresMessagesAddressedToOthers: in an engaged topic, a
// message that @-mentions a member other than the bot is left alone — no
// matter who sent it (a human or another bot simulating a person). /status
// works as a probe that needs no fx session.
func TestReplyGateIgnoresMessagesAddressedToOthers(t *testing.T) {
	b, fake := gateBridge(t)
	key := "group:oc_g:thread:om_root"
	engagedTopic(b, key)

	// A human @-mentioning another member: ignored.
	b.handleMessage(groupMsg("om_at_other", "user", "ou_alice",
		[]feishu.Mention{{Key: "@_user_1", OpenID: "ou_bob", Name: "Bob"}}, "/status"))
	if got := replyCount(fake); got != 0 {
		t.Fatalf("human message addressed to others should be ignored, replies=%d", got)
	}
	if b.lookupConversation(key) != nil {
		t.Fatal("ignored message must not create a conversation")
	}

	// A bot-sender automation post @-mentioning a user is ignored too: bots
	// follow the same rules as people.
	b.handleMessage(groupMsg("om_bot_at_user", "bot", "ou_public_bot",
		[]feishu.Mention{{Key: "@_user_1", OpenID: "ou_alice", Name: "Alice"}}, "/status"))
	if got := replyCount(fake); got != 0 {
		t.Fatalf("bot message addressed to others should be ignored, replies=%d", got)
	}

	// A bot-sender automation post without mentions passes.
	b.handleMessage(groupMsg("om_bot_plain", "bot", "ou_public_bot", nil, "/status"))
	waitReplyCount(t, fake, 1)
}

// TestReplyCommandTogglesMentionOnly: /reply mention quiets the current
// topic in memory, /reply always restores, and the group-level mode adjusts
// the effective groupPolicy and is inherited by topics.
func TestReplyCommandTogglesMentionOnly(t *testing.T) {
	b, fake := gateBridge(t)
	key := "group:oc_g:thread:om_root"
	engagedTopic(b, key)

	b.handleMessage(groupMsg("om_reply_mention", "user", "ou_alice", nil, "/reply mention"))
	waitReplyCount(t, fake, 1)
	if mentionOnly, set := b.topicReplyMentionOnly(key, "oc_g"); !set || !mentionOnly {
		t.Fatalf("topic mode = %v/%v, want mention", mentionOnly, set)
	}

	// While mention-only, a plain message is ignored even in an engaged topic.
	before := replyCount(fake)
	b.handleMessage(groupMsg("om_quiet", "user", "ou_alice", nil, "有人吗"))
	if got := replyCount(fake); got != before {
		t.Fatalf("mention-only topic should ignore plain messages: %d -> %d", before, got)
	}
	if b.lookupConversation(key) != nil {
		t.Fatal("ignored message must not create a conversation")
	}

	// /reply always restores normal replies and clears the topic override.
	b.handleMessage(groupMsg("om_reply_always", "user", "ou_alice", nil, "/reply always"))
	waitReplyCount(t, fake, 2)
	if _, set := b.topicReplyMentionOnly(key, "oc_g"); set {
		t.Fatal("topic override should be cleared by always")
	}
	if !strings.Contains(fake.replyBody[1], "已恢复") {
		t.Fatalf("always switch reply = %q", fake.replyBody[1])
	}

	// /reply without an argument reports the current mode.
	b.handleMessage(groupMsg("om_reply_query", "user", "ou_alice", nil, "/reply"))
	waitReplyCount(t, fake, 3)
	if !strings.Contains(fake.replyBody[2], "回复所有消息") {
		t.Fatalf("mode query reply = %q", fake.replyBody[2])
	}
}

// TestGroupReplyModeScope: /reply group and set_reply_mode scope=group adjust
// the effective groupPolicy, are admin-only, persist to replymodes.toml, and
// are inherited by topics.
func TestGroupReplyModeScope(t *testing.T) {
	b, fake := gateBridge(t)
	chatID := "oc_g"

	// Non-admin cannot change the group mode.
	b.handleMessage(groupMsg("om_group_non_admin", "user", "ou_mallory", nil, "/reply group mention"))
	if _, set := b.groupReplyMentionOnly(chatID); set {
		t.Fatal("non-admin must not change the group mode")
	}

	// Admin switches the group to mention-only: persisted, groupPolicy
	// adjusted, topics inherit.
	b.handleMessage(groupMsg("om_group_mention", "user", "ou_alice", nil, "/reply group mention"))
	if mentionOnly, set := b.groupReplyMentionOnly(chatID); !set || !mentionOnly {
		t.Fatalf("group mode = %v/%v, want mention", mentionOnly, set)
	}
	if got := b.effectiveGroupPolicy(chatID); got != "mention" {
		t.Fatalf("effective groupPolicy = %q, want mention", got)
	}

	// A brand-new topic inherits the group mode: an un-mentioned plain
	// message is ignored even though the policy would allow engaged topics.
	otherKey := "group:oc_g:thread:om_other"
	engagedTopic(b, otherKey)
	before := replyCount(fake)
	b.handleMessage(groupMsg("om_inherit_quiet", "user", "ou_alice", nil, "有人吗"))
	if got := replyCount(fake); got != before {
		t.Fatalf("inherited mention-only should ignore plain messages: %d -> %d", before, got)
	}

	// The override persists in replymodes.toml.
	path := filepath.Join(filepath.Dir(b.cfg.Apps["default"].StatePath), "replymodes.toml")
	store, err := state.OpenReplyModes(path)
	if err != nil {
		t.Fatal(err)
	}
	if mentionOnly, set := store.Get(chatID); !set || !mentionOnly {
		t.Fatalf("replymodes.toml = %v/%v, want mention", mentionOnly, set)
	}

	// Tool scope=group with a non-admin sender is rejected.
	attachConv(b, otherKey, "oc_g", "ou_mallory")
	if _, err := b.handleSetReplyMode(context.Background(), otherKey,
		json.RawMessage(`{"mode":"mention","scope":"group"}`)); err == nil {
		t.Fatal("non-admin tool call should fail")
	}

	// Admin tool call to always: groupPolicy adjusted to open, so a
	// non-engaged /status passes.
	b.convs[otherKey].sender.Store("ou_alice")
	res, err := b.handleSetReplyMode(context.Background(), otherKey,
		json.RawMessage(`{"mode":"always","scope":"group"}`))
	if err != nil {
		t.Fatal(err)
	}
	if res == "" || b.effectiveGroupPolicy(chatID) != "open" {
		t.Fatalf("always mode: res=%q policy=%q", res, b.effectiveGroupPolicy(chatID))
	}
	b.handleMessage(groupMsg("om_open_status", "user", "ou_alice", nil, "/status"))
	waitReplyCount(t, fake, 1)

	// default clears the override: back to the configured mention policy.
	if _, err := b.handleSetReplyMode(context.Background(), otherKey,
		json.RawMessage(`{"mode":"default","scope":"group"}`)); err != nil {
		t.Fatal(err)
	}
	if _, set := b.groupReplyMentionOnly(chatID); set {
		t.Fatal("default should clear the group override")
	}
	if got := b.effectiveGroupPolicy(chatID); got != "mention" {
		t.Fatalf("effective groupPolicy after default = %q, want mention", got)
	}
}

// attachConv registers a conversation for key so tool calls that need the
// active session (sender attribution) find it.
func attachConv(b *Bridge, key, chatID, sender string) {
	conv := &conversation{key: key, chatID: chatID}
	conv.feishuMCP.Store(true)
	conv.sender.Store(sender)
	b.convs[key] = conv
}

// TestSetReplyModeTool: topic scope is in-memory; p2p and bad input fail.
func TestSetReplyModeTool(t *testing.T) {
	b, _ := gateBridge(t)
	key := "group:oc_g:thread:om_root"
	attachConv(b, key, "oc_g", "ou_alice")

	res, err := b.handleSetReplyMode(context.Background(), key, json.RawMessage(`{"mode":"mention"}`))
	if err != nil {
		t.Fatal(err)
	}
	if mentionOnly, set := b.topicReplyMentionOnly(key, "oc_g"); !set || !mentionOnly {
		t.Fatalf("topic mode = %v/%v, want mention", mentionOnly, set)
	}
	if res == "" {
		t.Fatal("empty tool result")
	}

	if res, err = b.handleSetReplyMode(context.Background(), key, json.RawMessage(`{"mode":"default"}`)); err != nil {
		t.Fatal(err)
	}
	if _, set := b.topicReplyMentionOnly(key, "oc_g"); set {
		t.Fatal("default should clear the topic override")
	}
	if res == "" {
		t.Fatal("empty tool result")
	}

	if _, err := b.handleSetReplyMode(context.Background(), key, json.RawMessage(`{"mode":"bogus"}`)); err == nil {
		t.Fatal("invalid mode should fail")
	}
	if _, err := b.handleSetReplyMode(context.Background(), key, json.RawMessage(`{"mode":"mention","scope":"chat"}`)); err == nil {
		t.Fatal("invalid scope should fail")
	}
	if _, err := b.handleSetReplyMode(context.Background(), "p2p:ou_x", json.RawMessage(`{"mode":"mention"}`)); err == nil {
		t.Fatal("p2p should reject the mode switch")
	}
}
