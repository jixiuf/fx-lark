package bridge

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fx-lark/internal/config"
	"fx-lark/internal/feishu"
	"fx-lark/internal/state"
)

func TestPerChatCapabilityPlans(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{
		MCP:             "none",
		Skills:          "all",
		PermissionMode:  "auto",
		GroupPolicy:     "mention",
		AllowedCommands: []string{"git *"},
		DeniedCommands:  []string{"rm -rf *"},
		AllowedTools:    []string{"read_file"},
		DeniedTools:     []string{"shell"},
		GroupOverrides: map[string]config.GroupConfig{
			"oc_group": {
				MCP:             "feishu",
				Skills:          "none",
				PermissionMode:  "ask",
				GroupPolicy:     "open",
				AllowedCommands: []string{"go test *"},
				DeniedCommands:  []string{"curl *"},
				AllowedTools:    []string{"grep_files"},
				DeniedTools:     []string{"web_fetch"},
				AllowedPaths:    []string{"~/project"},
				DeniedPaths:     []string{"~/project/.env"},
				WritePaths:      []string{"~/project/docs"},
				AllowedDomains:  []string{"docs.example.com"},
				DeniedDomains:   []string{"bad.example.com"},
			},
		},
	}
	b := New(cfg, nil, nil, nil)
	if b.initErr != nil {
		t.Fatal(b.initErr)
	}
	if b.planForChat("oc_group").mcpFilter.Allows("feishu") == false {
		t.Fatal("group mcp override should allow feishu")
	}
	if b.planForChat("oc_other").mcpFilter.Allows("feishu") {
		t.Fatal("default mcp filter should deny feishu")
	}
	if !b.planForChat("oc_group").skillsFilter.IsNone() {
		t.Fatalf("group skills override = %s", b.planForChat("oc_group").skillsFilter.String())
	}
	if !b.planForChat("oc_other").skillsFilter.IsAll() {
		t.Fatalf("default skills = %s", b.planForChat("oc_other").skillsFilter.String())
	}
	if !b.anyFeishuMCPEnabled() {
		t.Fatal("anyFeishuMCPEnabled should see group override")
	}
	if got := cfg.PermissionModeForChat("oc_group"); got != "ask" {
		t.Fatalf("permissionMode = %q", got)
	}
	if got := cfg.GroupPolicyForChat("oc_group"); got != "open" {
		t.Fatalf("groupPolicy = %q", got)
	}
	if got := b.planForChat("oc_group").allowedCommands; len(got) != 1 || got[0] != "go test *" {
		t.Fatalf("group allowedCommands = %v", got)
	}
	if got := b.planForChat("oc_group").deniedCommands; len(got) != 1 || got[0] != "curl *" {
		t.Fatalf("group deniedCommands = %v", got)
	}
	if got := b.planForChat("oc_other").allowedCommands; len(got) != 1 || got[0] != "git *" {
		t.Fatalf("default allowedCommands = %v", got)
	}
	if got := b.planForChat("oc_other").deniedCommands; len(got) != 1 || got[0] != "rm -rf *" {
		t.Fatalf("default deniedCommands = %v", got)
	}
	if got := b.planForChat("oc_group").allowedTools; len(got) != 1 || got[0] != "grep_files" {
		t.Fatalf("group allowedTools = %v", got)
	}
	if got := b.planForChat("oc_other").allowedTools; len(got) != 1 || got[0] != "read_file" {
		t.Fatalf("default allowedTools = %v", got)
	}
	if got := b.planForChat("oc_group").policy().Env(); len(got) == 0 {
		t.Fatal("expected policy env for group")
	}
}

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
	conv := b.getConversation(key, "oc_test", b.planForChat("oc_test"))
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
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

	deadline := time.Now().Add(90 * time.Second)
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

func TestQuotedContextFetch(t *testing.T) {
	b, _, _ := newTestBridge(t)
	msg := &feishu.Message{
		MessageID: "om_child",
		ParentID:  "om_parent",
		ChatType:  "p2p",
		MsgType:   "text",
		Content:   `{"text":"你能看到我 quote 的消息吗"}`,
	}
	got, att := b.buildPrompt(context.Background(), b.cfg.Workspace, msg, "你能看到我 quote 的消息吗")
	if len(att.images) != 0 {
		t.Fatalf("unexpected images: %d", len(att.images))
	}
	if !strings.Contains(got, "[引用消息]") || !strings.Contains(got, "被引用的原文") || !strings.Contains(got, "你能看到我 quote 的消息吗") {
		t.Fatalf("quoted prompt = %q", got)
	}
	// Missing quoted message falls back to the original text.
	missing := &feishu.Message{MessageID: "om_child2", ParentID: "om_missing", ChatType: "p2p", MsgType: "text"}
	if got, att := b.buildPrompt(context.Background(), b.cfg.Workspace, missing, "原消息"); got != "原消息" || len(att.images) != 0 {
		t.Fatalf("missing quote fallback = %q images=%d", got, len(att.images))
	}
}

func TestImagePromptAttachments(t *testing.T) {
	b, _, _ := newTestBridge(t)
	msg := &feishu.Message{
		MessageID: "om_img",
		ChatType:  "p2p",
		MsgType:   "image",
		Content:   `{"image_key":"img_key"}`,
	}
	_, att := b.buildPrompt(context.Background(), b.cfg.Workspace, msg, "用户发送了一张图片")
	if len(att.images) != 1 || att.images[0].MimeType != "image/png" {
		t.Fatalf("images = %+v", att.images)
	}
	data, err := base64.StdEncoding.DecodeString(att.images[0].Data)
	if err != nil || string(data) != "PNGDATA" {
		t.Fatalf("decoded image = %q, %v", data, err)
	}

	quoted := &feishu.Message{
		MessageID: "om_child_img",
		ParentID:  "om_quote_img",
		ChatType:  "p2p",
		MsgType:   "text",
		Content:   `{"text":"这是什么？"}`,
	}
	text, quotedAtt := b.buildPrompt(context.Background(), b.cfg.Workspace, quoted, "这是什么？")
	if !strings.Contains(text, "[引用消息]") || !strings.Contains(text, "[图片]") || !strings.Contains(text, "这是什么？") {
		t.Fatalf("quoted image prompt = %q", text)
	}
	if len(quotedAtt.images) != 1 || quotedAtt.images[0].MimeType != "image/png" {
		t.Fatalf("quoted images = %+v", quotedAtt.images)
	}
}

func TestMergeForwardQuotedAndDirect(t *testing.T) {
	b, _, _ := newTestBridge(t)
	quoted := &feishu.Message{
		MessageID: "om_q_merge",
		ParentID:  "om_merge_quote",
		ChatType:  "p2p",
		MsgType:   "text",
		Content:   `{"text":"总结一下"}`,
	}
	text, mergeAtt := b.buildPrompt(context.Background(), b.cfg.Workspace, quoted, "总结一下")
	if !strings.Contains(text, "合并转发消息（2 条）") || !strings.Contains(text, "第一条消息") || !strings.Contains(text, "[图片]") || !strings.Contains(text, "总结一下") {
		t.Fatalf("quoted merge prompt = %q", text)
	}
	if len(mergeAtt.images) != 1 || mergeAtt.images[0].MimeType != "image/png" {
		t.Fatalf("quoted merge images = %+v", mergeAtt.images)
	}

	direct := &feishu.Message{
		MessageID: "om_merge_quote",
		ChatType:  "p2p",
		MsgType:   "merge_forward",
		Content:   `{"content":"[Merged and Forwarded Message]"}`,
	}
	directText, directAtt := b.buildPrompt(context.Background(), b.cfg.Workspace, direct, "用户发送了一条合并转发消息")
	if !strings.Contains(directText, "合并转发消息（2 条）") || !strings.Contains(directText, "第一条消息") || len(directAtt.images) != 1 {
		t.Fatalf("direct merge prompt = %q images=%d", directText, len(directAtt.images))
	}
}

func TestFilePromptAttachment(t *testing.T) {
	b, _, _ := newTestBridge(t)
	msg := &feishu.Message{
		MessageID: "om_file",
		ChatType:  "p2p",
		MsgType:   "file",
		Content:   `{"file_key":"file_key","file_name":"note.txt"}`,
	}
	text, att := b.buildPrompt(context.Background(), b.cfg.Workspace, msg, "用户发送了文件：note.txt")
	if text != "用户发送了文件：note.txt" {
		t.Fatalf("prompt text = %q", text)
	}
	if len(att.files) != 1 {
		t.Fatalf("files = %+v", att.files)
	}
	file := att.files[0]
	if file.Name != "note.txt" || file.Text != "hello file" || !strings.HasPrefix(file.MIMEType, "text/") {
		t.Fatalf("file = %+v", file)
	}
	if !strings.HasSuffix(file.Path, "/.fx-lark-files/om_file/note.txt") {
		t.Fatalf("file path = %q", file.Path)
	}
	if data, err := os.ReadFile(file.Path); err != nil || string(data) != "hello file" {
		t.Fatalf("saved file = %q, %v", data, err)
	}
}

func TestMessageContextBlockAndCachedCard(t *testing.T) {
	b, _, _ := newTestBridge(t)
	msg := &feishu.Message{
		MessageID:    "om_meta",
		ChatID:       "oc_meta",
		ChatType:     "group",
		SenderOpenID: "ou_user",
		ThreadID:     "omt_1",
		RootID:       "om_root",
		ParentID:     "om_parent",
		MsgType:      "text",
	}
	block := b.messageContextBlock(context.Background(), msg, "om_root")
	for _, want := range []string{
		"[飞书消息上下文]", "message_id=om_meta", "chat_id=oc_meta",
		"chat_name=Agent Event 3bfadcbd", "chat_mode=group/chat",
		"sender_open_id=ou_user", "thread_id=omt_1", "root_id=om_root",
		"parent_id=om_parent", "quoted_message_id=om_parent", "topic_root_id=om_root",
	} {
		if !strings.Contains(block, want) {
			t.Fatalf("context block missing %q:\n%s", want, block)
		}
	}

	b.feishu.RememberSentText("om_card", "这是机器人之前的真实回复内容")
	quoteMsg := &feishu.Message{
		MessageID: "om_quote_card",
		ParentID:  "om_card",
		ChatType:  "p2p",
		MsgType:   "text",
		Content:   `{"text":"继续"}`,
	}
	got, _ := b.buildPrompt(context.Background(), b.cfg.Workspace, quoteMsg, "继续")
	if !strings.Contains(got, "这是机器人之前的真实回复内容") || strings.Contains(got, "请升级至最新版本客户端") {
		t.Fatalf("cached card prompt = %q", got)
	}
}

func TestInjectTopicRootOnce(t *testing.T) {
	b, _, _ := newTestBridge(t)
	key := "group:oc_topic:thread:om_topic_root"
	conv := &conversation{key: key}
	msg := &feishu.Message{
		MessageID: "om_reply",
		ChatID:    "oc_topic",
		ChatType:  "group",
		RootID:    "om_topic_root",
		MsgType:   "text",
		Content:   `{"text":"本话题的主题是什么"}`,
	}
	original := "[引用消息]\n[interactive]\n...\n\n[当前消息]\n本话题的主题是什么"
	got, att, rootID := b.injectTopicRoot(context.Background(), conv, msg, original, promptAttachments{})
	if rootID != "om_topic_root" || len(att.images) != 0 || len(att.files) != 0 {
		t.Fatalf("rootID=%q images=%d files=%d", rootID, len(att.images), len(att.files))
	}
	if !strings.HasPrefix(got, "[话题根消息]\n") || !strings.Contains(got, "这是话题B 的第1 条消息") || !strings.Contains(got, original) {
		t.Fatalf("injected prompt = %q", got)
	}
	if err := b.store.MarkTopicRoot(key, rootID); err != nil {
		t.Fatal(err)
	}
	again, _, rootID2 := b.injectTopicRoot(context.Background(), conv, msg, original, promptAttachments{})
	if rootID2 != "" || again != original {
		t.Fatalf("second injection rootID=%q prompt=%q", rootID2, again)
	}
	if err := b.store.DeleteSession(key); err != nil {
		t.Fatal(err)
	}
	_, _, rootID3 := b.injectTopicRoot(context.Background(), conv, msg, original, promptAttachments{})
	if rootID3 != "om_topic_root" {
		t.Fatalf("after reset rootID=%q", rootID3)
	}

	threadMsg := &feishu.Message{
		MessageID: "om_reply_thread",
		ChatID:    "oc_topic",
		ChatType:  "group",
		ThreadID:  "omt_thread",
		MsgType:   "text",
		Content:   `{"text":"话题内回复"}`,
	}
	gotThread, _, threadRootID := b.injectTopicRoot(context.Background(), &conversation{key: "group:oc_topic:thread:omt_thread"}, threadMsg, "话题内回复", promptAttachments{})
	if threadRootID != "om_thread_root" || !strings.Contains(gotThread, "这是话题A 的第1 条消息") {
		t.Fatalf("thread root injection rootID=%q prompt=%q", threadRootID, gotThread)
	}
}

func TestBotSenderMessagesProcessed(t *testing.T) {
	b, _, fake := newTestBridge(t)
	b.cfg.GroupPolicy = "mention"
	b.botOpenID = "ou_bot"

	// Another bot's slash command is processed even without a mention:
	// sender_type "bot" must pass the sender gate.
	msg := &feishu.Message{
		MessageID:    "om_bot_status",
		ChatID:       "oc_group",
		ChatType:     "group",
		SenderOpenID: "ou_other_bot",
		SenderType:   "bot",
		MsgType:      "text",
		Content:      `{"text":"/status"}`,
	}
	b.handleMessage(msg)

	deadline := time.Now().Add(5 * time.Second)
	processed := false
	for time.Now().Before(deadline) {
		fake.mu.Lock()
		replies := fake.replies
		fake.mu.Unlock()
		if replies > 0 {
			processed = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !processed {
		t.Fatal("bot sender message was not processed")
	}

	// The bot's own messages are dropped to avoid reply loops.
	self := &feishu.Message{
		MessageID:    "om_self_status",
		ChatID:       "oc_group",
		ChatType:     "group",
		SenderOpenID: "ou_bot",
		SenderType:   "bot",
		MsgType:      "text",
		Content:      `{"text":"/status"}`,
	}
	b.handleMessage(self)
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.replies != 1 {
		t.Fatalf("self message should not be processed, replies=%d", fake.replies)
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
	deadline := time.Now().Add(90 * time.Second)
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

func TestIdleExpired(t *testing.T) {
	now := time.Now()
	if idleExpired(now, now, 0) {
		t.Fatal("timeout 0 disables reaping")
	}
	if idleExpired(now, now, time.Hour) {
		t.Fatal("fresh activity should not expire")
	}
	if !idleExpired(now.Add(-2*time.Hour), now, time.Hour) {
		t.Fatal("stale activity should expire")
	}
	if idleExpired(time.Time{}, now, time.Hour) {
		t.Fatal("zero last activity (fresh conversation) should not expire")
	}
}

func TestIdleReapConfig(t *testing.T) {
	cfg := &config.Config{
		MCP:                   "none",
		Skills:                "all",
		PermissionMode:        "auto",
		GroupPolicy:           "mention",
		SessionIdleTimeoutSec: ptrInt(3600),
		GroupOverrides:        map[string]config.GroupConfig{},
	}
	b := New(cfg, nil, nil, nil)
	if b.initErr != nil {
		t.Fatal(b.initErr)
	}
	if b.idleTimeout() != time.Hour {
		t.Fatalf("idleTimeout = %v", b.idleTimeout())
	}
	disabled := &config.Config{SessionIdleTimeoutSec: ptrInt(0)}
	b2 := New(disabled, nil, nil, nil)
	if b2.idleTimeout() != 0 {
		t.Fatalf("disabled idleTimeout = %v", b2.idleTimeout())
	}
}

func ptrInt(v int) *int { return &v }

func TestTopicHint(t *testing.T) {
	// The bare config would derive replymodes.toml from the real ~/.fx-lark;
	// keep the persisted store in a temp dir.
	t.Setenv("FX_LARK_STATE_PATH", filepath.Join(t.TempDir(), "state.json"))
	b := New(&config.Config{}, nil, nil, nil)
	if got := b.topicHint(&feishu.Message{ChatType: "p2p"}); got != "" {
		t.Fatalf("p2p should have no hint, got %q", got)
	}
	if got := b.topicHint(&feishu.Message{ChatType: "group", ThreadID: "om_t"}); got != "" {
		t.Fatalf("thread reply should have no hint, got %q", got)
	}
	if got := b.topicHint(&feishu.Message{ChatType: "group", RootID: "om_r"}); got != "" {
		t.Fatalf("quoted reply should have no hint, got %q", got)
	}
	if got := b.topicHint(&feishu.Message{ChatType: "group", ParentID: "om_p"}); got != "" {
		t.Fatalf("nested reply should have no hint, got %q", got)
	}
	if got := b.topicHint(&feishu.Message{ChatType: "group"}); got == "" || !strings.Contains(got, "创建话题") {
		t.Fatalf("bare mention should get hint, got %q", got)
	}
	if got := b.topicHint(nil); got != "" {
		t.Fatalf("nil message should have no hint, got %q", got)
	}
	// Shared session mode never creates topics.
	if err := b.replyModes.SetSessionMode("oc_shared", "shared"); err != nil {
		t.Fatal(err)
	}
	if got := b.topicHint(&feishu.Message{ChatType: "group", ChatID: "oc_shared"}); got != "" {
		t.Fatalf("shared session mode should have no hint, got %q", got)
	}
}

func TestReplyInThreadDecision(t *testing.T) {
	cfg := &config.Config{MCP: "none", Skills: "all", PermissionMode: "auto", GroupPolicy: "mention", GroupOverrides: map[string]config.GroupConfig{}}
	b := New(cfg, nil, nil, nil)
	ctx := context.Background()

	// Unknown chat (no cached info): bare group mention → try topic creation.
	if !b.replyInThread(ctx, &feishu.Message{ChatType: "group", ChatID: "oc_a"}) {
		t.Fatal("bare group mention should reply in thread")
	}
	// Topic-form group: plain reply already joins the topic.
	b.chatMu.Lock()
	b.chatCache["oc_topic"] = feishu.ChatInfo{ChatID: "oc_topic", ChatMode: "group", GroupMessageType: "thread"}
	b.chatCache["oc_mode"] = feishu.ChatInfo{ChatID: "oc_mode", ChatMode: "topic"}
	b.chatMu.Unlock()
	if b.replyInThread(ctx, &feishu.Message{ChatType: "group", ChatID: "oc_topic"}) {
		t.Fatal("topic-form group should not force reply_in_thread")
	}
	if b.replyInThread(ctx, &feishu.Message{ChatType: "group", ChatID: "oc_mode"}) {
		t.Fatal("topic chat mode should not force reply_in_thread")
	}
	// Replies inside a thread never force it.
	if b.replyInThread(ctx, &feishu.Message{ChatType: "group", ChatID: "oc_a", ThreadID: "omt_x"}) {
		t.Fatal("thread reply should not force reply_in_thread")
	}
	// P2P: a plain message keeps the shared session; a bare @-mention opens
	// its own topic; an in-thread reply never re-creates one.
	if b.replyInThread(ctx, &feishu.Message{ChatType: "p2p", ChatID: "oc_p2p"}) {
		t.Fatal("plain p2p message should not force reply_in_thread")
	}
	if !b.replyInThread(ctx, &feishu.Message{ChatType: "p2p", ChatID: "oc_p2p", MessageID: "om_x", Mentions: []feishu.Mention{{OpenID: "ou_bot"}}}) {
		t.Fatal("p2p @-mention should create a topic")
	}
	if b.replyInThread(ctx, &feishu.Message{ChatType: "p2p", ChatID: "oc_p2p", MessageID: "om_y", RootID: "om_root", Mentions: []feishu.Mention{{OpenID: "ou_bot"}}}) {
		t.Fatal("in-thread p2p reply should not re-create a topic")
	}
}

func TestEngagedTopicBypassesMention(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	store, err := state.Open(filepath.Join(home, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		MCP:            "none",
		Skills:         "all",
		PermissionMode: "auto",
		GroupPolicy:    "mention",
		GroupOverrides: map[string]config.GroupConfig{},
	}
	b := New(cfg, nil, store, nil)

	key := "group:oc_x:thread:om_root"
	// Not engaged yet: fresh key does not bypass the mention gate.
	if b.engagedTopic(key) {
		t.Fatal("fresh key should not be engaged")
	}
	// A persisted session for the key marks the topic as engaged.
	if err := store.Set(key, state.Conversation{SessionID: "sess_1", Workspace: "/tmp"}); err != nil {
		t.Fatal(err)
	}
	if !b.engagedTopic(key) {
		t.Fatal("persisted session should engage the topic")
	}
}

// TestMessageIgnoredMatching: ignoreMessagePatterns use case-insensitive
// wildcard matching over the whole parsed text; a group list overrides the
// app-level list and an explicit [] disables ignoring.
func TestMessageIgnoredMatching(t *testing.T) {
	cfg := &config.Config{
		MCP:                   "none",
		Skills:                "all",
		PermissionMode:        "auto",
		GroupPolicy:           "mention",
		IgnoreMessagePatterns: []string{"签到*", "已读 *"},
		GroupOverrides: map[string]config.GroupConfig{
			"oc_group": {IgnoreMessagePatterns: []string{"ok"}},
			"oc_clear": {IgnoreMessagePatterns: []string{}},
		},
	}
	b := New(cfg, nil, nil, nil)
	if b.initErr != nil {
		t.Fatal(b.initErr)
	}
	cases := []struct {
		chatID, text string
		want         bool
	}{
		{"oc_other", "签到机", true},
		{"oc_other", "签到", true},
		{"oc_other", "已读 请忽略", true},
		{"oc_other", "已读", false},
		{"oc_other", "早上好", false},
		{"oc_group", "OK", true},   // group override, case-insensitive
		{"oc_group", "签到机", false}, // override replaces the app list
		{"oc_clear", "签到机", false}, // explicit [] disables ignoring
		{"oc_clear", "OK", false},
	}
	for _, tc := range cases {
		if got := b.messageIgnored(tc.chatID, tc.text); got != tc.want {
			t.Fatalf("messageIgnored(%s, %q) = %v, want %v", tc.chatID, tc.text, got, tc.want)
		}
	}
}

// TestIgnoreMessagePatternsDropsMessages: a matching message is dropped
// silently — no reply, no conversation — while other messages in the same
// engaged topic still go through.
func TestIgnoreMessagePatternsDropsMessages(t *testing.T) {
	b, fake := gateBridge(t)
	b.cfg.GroupOverrides = map[string]config.GroupConfig{
		"oc_g": {IgnoreMessagePatterns: []string{"签到*", "ok"}},
	}
	key := "group:oc_g:thread:om_root"
	engagedTopic(b, key)

	b.handleMessage(groupMsg("om_ignore_sign", "user", "ou_member", nil, "签到啦"))
	b.handleMessage(groupMsg("om_ignore_ok", "user", "ou_member", nil, "OK"))
	if got := replyCount(fake); got != 0 {
		t.Fatalf("ignored messages produced %d replies", got)
	}
	if b.lookupConversation(key) != nil {
		t.Fatal("ignored message must not create a conversation")
	}

	// A message matching no pattern is processed normally.
	b.handleMessage(groupMsg("om_ignore_status", "user", "ou_alice", nil, "/status"))
	waitReplyCount(t, fake, 1)
}

// TestP2PTopicSessions: a bare @-mention in p2p opens its own topic session
// (the reply asks Feishu to anchor a topic on it), replies inside that thread
// continue it, and plain messages keep the chat-wide shared session.
func TestP2PTopicSessions(t *testing.T) {
	b, fake := gateBridge(t)

	mentionMsg := func(id, content string, mentions []feishu.Mention, rootID, threadID string) *feishu.Message {
		return &feishu.Message{
			MessageID:    id,
			ChatID:       "oc_p2p",
			ChatType:     "p2p",
			SenderOpenID: "ou_owner",
			SenderType:   "user",
			MsgType:      "text",
			Content:      content,
			Mentions:     mentions,
			RootID:       rootID,
			ThreadID:     threadID,
		}
	}
	botMention := []feishu.Mention{{Key: "@_user_1", OpenID: "ou_bot", MentionedType: "bot"}}

	// The @-mention opens its own topic session and the bot's reply asks
	// Feishu to create a topic anchored on it.
	b.handleMessage(mentionMsg("om_p2p_mention", `{"text":"@_user_1 帮我做个事"}`, botMention, "", ""))
	key := "p2p:ou_owner:thread:om_p2p_mention"
	conv := b.lookupConversation(key)
	if conv == nil {
		t.Fatal("p2p @-mention should create its own topic conversation")
	}
	waitReplyCount(t, fake, 1)
	fake.mu.Lock()
	body := fake.replyBody[0]
	fake.mu.Unlock()
	if !strings.Contains(body, `"reply_in_thread":true`) {
		t.Fatalf("p2p @-mention reply should ask for a topic: %s", body)
	}

	// A reply inside that thread lands in the same session.
	b.handleMessage(mentionMsg("om_p2p_reply", `{"text":"继续这个话题"}`, nil, "om_p2p_mention", "omt_p2p"))
	if b.lookupConversation(key) != conv {
		t.Fatal("p2p thread reply should continue the topic session")
	}

	// A plain p2p message keeps the chat-wide shared session.
	b.handleMessage(mentionMsg("om_p2p_plain", `{"text":"普通消息"}`, nil, "", ""))
	if b.lookupConversation("p2p:ou_owner") == nil {
		t.Fatal("plain p2p message should use the shared session")
	}
	if b.lookupConversation(key) != conv {
		t.Fatal("plain p2p message must not disturb the topic session")
	}
}

// TestStopOutsideBusyTopic: a bare /stop (chat-wide key) reaches a busy topic
// conversation of the same chat instead of reporting nothing to stop.
func TestStopOutsideBusyTopic(t *testing.T) {
	b, fake := gateBridge(t)

	// A busy topic: a pending ask_user question in its own topic session.
	key := "group:oc_g:thread:om_root"
	conv := b.getConversation(key, "oc_g", b.planForChat("oc_g"))
	conv.feishuMCP.Store(true)
	conv.setReplyTarget("om_ask")
	raw := json.RawMessage(`{"questions":[{"header":"部署","question":"选择方案？","options":[{"label":"蓝绿"}]}]}`)
	go func() {
		_, _ = b.handleAskTool(context.Background(), key, raw)
	}()
	waitPending(t, b, key)

	// A bare /stop (not inside the topic) still stops the busy topic.
	b.handleMessage(&feishu.Message{
		MessageID:    "om_stop_bare",
		ChatID:       "oc_g",
		ChatType:     "group",
		SenderOpenID: "ou_alice",
		SenderType:   "user",
		MsgType:      "text",
		Content:      `{"text":"/stop"}`,
	})
	if p := b.pendingForKey(key); p != nil {
		t.Fatal("bare /stop should cancel the busy topic's pending question")
	}
	fake.mu.Lock()
	body := fake.replyBody[len(fake.replyBody)-1]
	fake.mu.Unlock()
	if !strings.Contains(body, "已发送停止请求") {
		t.Fatalf("bare /stop reply = %q", body)
	}

	// Nothing busy left: /stop reports it.
	b.handleMessage(&feishu.Message{
		MessageID:    "om_stop_idle",
		ChatID:       "oc_g",
		ChatType:     "group",
		SenderOpenID: "ou_alice",
		SenderType:   "user",
		MsgType:      "text",
		Content:      `{"text":"/stop"}`,
	})
	fake.mu.Lock()
	idle := fake.replyBody[len(fake.replyBody)-1]
	fake.mu.Unlock()
	if !strings.Contains(idle, "当前没有进行中的处理") {
		t.Fatalf("idle /stop reply = %q", idle)
	}
}

// TestMissedTopicMessagesInjection: a processed turn in a topic prepends the
// topic messages produced after the last processed message — excluding the
// topic root, the bot's own replies and already-processed messages.
func TestMissedTopicMessagesInjection(t *testing.T) {
	b, _ := gateBridge(t)
	key := "group:oc_g:thread:om_m_root"
	if err := b.store.Set(key, state.Conversation{SessionID: "s1", LastMsgID: "om_m_1"}); err != nil {
		t.Fatal(err)
	}
	msg := &feishu.Message{
		MessageID:    "om_m_4",
		ChatID:       "oc_g",
		ChatType:     "group",
		ThreadID:     "omt_missed",
		RootID:       "om_m_root",
		SenderOpenID: "ou_alice",
		SenderType:   "user",
		MsgType:      "text",
		Content:      `{"text":"当前消息"}`,
	}
	conv := &conversation{key: key}
	prompt, _ := b.injectMissedTopicMessages(context.Background(), conv, msg, "正文", promptAttachments{})
	if !strings.HasPrefix(prompt, "[话题内未处理的消息]") || !strings.HasSuffix(prompt, "正文") {
		t.Fatalf("missed block should wrap the prompt: %q", prompt)
	}
	if !strings.Contains(prompt, "错过的闲聊") || !strings.Contains(prompt, "<ou_bob>") {
		t.Fatalf("missed message missing from prompt: %s", prompt)
	}
	for _, unwanted := range []string{"已处理的闲聊", "机器人的回复", "话题开头", "当前消息"} {
		if strings.Contains(prompt, unwanted) {
			t.Fatalf("prompt should not contain %q: %s", unwanted, prompt)
		}
	}

	// Without a watermark the whole thread counts as missed (root excepted).
	if err := b.store.Set(key, state.Conversation{SessionID: "s2"}); err != nil {
		t.Fatal(err)
	}
	prompt, _ = b.injectMissedTopicMessages(context.Background(), conv, msg, "正文", promptAttachments{})
	if !strings.Contains(prompt, "已处理的闲聊") || !strings.Contains(prompt, "错过的闲聊") {
		t.Fatalf("fresh conversation should catch up from the thread start: %s", prompt)
	}
	if strings.Contains(prompt, "机器人的回复") || strings.Contains(prompt, "话题开头") {
		t.Fatalf("fresh catch-up should still skip own replies and the root: %s", prompt)
	}
}

// TestGroupSharedSessionMode: /mode shared (admin-only, persisted) collapses
// every group message — @ mentions included — into the chat-wide session, and
// the bot stops creating topics.
func TestGroupSharedSessionMode(t *testing.T) {
	b, fake := gateBridge(t)

	// Non-admin cannot switch.
	b.handleMessage(groupMsg("om_mode_denied", "user", "ou_member", nil, "/mode shared"))
	fake.mu.Lock()
	body := fake.replyBody[len(fake.replyBody)-1]
	fake.mu.Unlock()
	if !strings.Contains(body, "仅管理员") {
		t.Fatalf("non-admin /mode reply = %q", body)
	}
	if mode, _ := b.replyModes.SessionMode("oc_g"); mode != "" {
		t.Fatalf("non-admin switch persisted %q", mode)
	}

	// Admin switches to shared mode.
	b.handleMessage(groupMsg("om_mode_shared", "user", "ou_alice", nil, "/mode shared"))
	if mode, _ := b.replyModes.SessionMode("oc_g"); mode != "shared" {
		t.Fatalf("session mode = %q, want shared", mode)
	}

	// A bare @-mention now lands in the chat-wide session and gets no topic.
	b.handleMessage(groupMsg("om_shared_mention", "user", "ou_alice",
		[]feishu.Mention{{Key: "@_user_1", OpenID: "ou_bot"}}, "帮我做件事"))
	if b.lookupConversation("group:oc_g") == nil {
		t.Fatal("shared mode should use the chat-wide session")
	}
	if b.lookupConversation("group:oc_g:thread:om_shared_mention") != nil {
		t.Fatal("shared mode must not create a topic session")
	}
	waitReplyCount(t, fake, 3)
	fake.mu.Lock()
	reply := fake.replyBody[len(fake.replyBody)-1]
	fake.mu.Unlock()
	if strings.Contains(reply, `"reply_in_thread":true`) || strings.Contains(reply, "创建话题") {
		t.Fatalf("shared mode reply should be plain without topic hint: %s", reply)
	}

	// /mode topic restores the default.
	b.handleMessage(groupMsg("om_mode_topic", "user", "ou_alice", nil, "/mode topic"))
	if mode, _ := b.replyModes.SessionMode("oc_g"); mode != "topic" {
		t.Fatalf("session mode = %q, want topic", mode)
	}
}

// TestNextTurnAction: busy-conversation routing per queue policy — steer
// plain text into the running turn, interrupt when nothing is queued, or
// queue behind it.
func TestNextTurnAction(t *testing.T) {
	cases := []struct {
		policy     string
		steerOK    bool
		queueEmpty bool
		want       string
	}{
		{"steer", true, true, "steer"},
		{"steer", true, false, "steer"}, // 已有排队也可 steer（进当前回合）
		{"steer", false, true, "queue"}, // 图片/文件消息不能 steer
		{"interrupt", true, true, "interrupt"},
		{"interrupt", false, true, "interrupt"},
		{"interrupt", true, false, "queue"}, // 已有排队积压时不打断
		{"wait", true, true, "queue"},
		{"unknown", true, true, "queue"},
	}
	for _, tc := range cases {
		if got := nextTurnAction(tc.policy, tc.steerOK, tc.queueEmpty); got != tc.want {
			t.Fatalf("nextTurnAction(%q,%v,%v) = %q, want %q", tc.policy, tc.steerOK, tc.queueEmpty, got, tc.want)
		}
	}
}

// TestQueueCommand: /queue switches the persisted queue policy — admin-only
// in groups, free in p2p.
func TestQueueCommand(t *testing.T) {
	b, fake := gateBridge(t)

	// Non-admin denied in group.
	b.handleMessage(groupMsg("om_q_denied", "user", "ou_member", nil, "/queue wait"))
	fake.mu.Lock()
	body := fake.replyBody[len(fake.replyBody)-1]
	fake.mu.Unlock()
	if !strings.Contains(body, "仅管理员") {
		t.Fatalf("non-admin /queue reply = %q", body)
	}
	if p, _ := b.replyModes.QueuePolicy("oc_g"); p != "" {
		t.Fatalf("non-admin switch persisted %q", p)
	}

	// Admin sets steer.
	b.handleMessage(groupMsg("om_q_steer", "user", "ou_alice", nil, "/queue steer"))
	if p, _ := b.replyModes.QueuePolicy("oc_g"); p != "steer" {
		t.Fatalf("queue policy = %q, want steer", p)
	}

	// P2P: free switch.
	b.handleMessage(&feishu.Message{
		MessageID: "om_q_p2p", ChatID: "oc_p2p_chat", ChatType: "p2p",
		SenderOpenID: "ou_owner", SenderType: "user", MsgType: "text",
		Content: `{"text":"/queue wait"}`,
	})
	if p, _ := b.replyModes.QueuePolicy("oc_p2p_chat"); p != "wait" {
		t.Fatalf("p2p queue policy = %q, want wait", p)
	}
}

// TestSessionGapExceeded: the gap trigger fires on chat-wide shared sessions
// — p2p plain messages and group shared mode — after the configured gap;
// topic sessions and gapSec=0 never trigger it.
func TestSessionGapExceeded(t *testing.T) {
	b, _ := gateBridge(t)
	gmsg := groupMsg("om_gap", "user", "ou_alice", nil, "继续")

	// Group topic mode never triggers, even with an old watermark.
	gconv := &conversation{key: "group:oc_g", chatID: "oc_g"}
	if err := b.store.Set("group:oc_g", state.Conversation{LastMsgID: "om_old", LastMsgAt: time.Now().Add(-11 * time.Minute).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	if b.sessionGapExceeded(gconv, gmsg) {
		t.Fatal("group topic mode should never trigger")
	}

	// Group shared mode triggers after the configured gap.
	if err := b.replyModes.SetSessionMode("oc_g", "shared"); err != nil {
		t.Fatal(err)
	}
	if !b.sessionGapExceeded(gconv, gmsg) {
		t.Fatal("10min+ gap in shared mode should trigger")
	}
	// gapSec=0 disables.
	zero := 0
	b.cfg.SessionGapAskSec = &zero
	if b.sessionGapExceeded(gconv, gmsg) {
		t.Fatal("gapSec=0 should disable the trigger")
	}
	b.cfg.SessionGapAskSec = nil

	// p2p: plain messages use the shared session and trigger after the gap.
	pconv := &conversation{key: "p2p:ou_owner", chatID: "oc_p2p_chat"}
	pmsg := &feishu.Message{
		MessageID: "om_p2p_gap", ChatID: "oc_p2p_chat", ChatType: "p2p",
		SenderOpenID: "ou_owner", SenderType: "user", MsgType: "text", Content: `{"text":"继续"}`,
	}
	if err := b.store.Set("p2p:ou_owner", state.Conversation{LastMsgID: "om_p0", LastMsgAt: time.Now().UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	if b.sessionGapExceeded(pconv, pmsg) {
		t.Fatal("recent p2p turn should not trigger")
	}
	if err := b.store.Set("p2p:ou_owner", state.Conversation{LastMsgID: "om_p0", LastMsgAt: time.Now().Add(-11 * time.Minute).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	if !b.sessionGapExceeded(pconv, pmsg) {
		t.Fatal("p2p 10min+ gap should trigger")
	}
	// Topic sessions are isolated and never trigger.
	tconv := &conversation{key: "p2p:ou_owner:thread:om_root"}
	if b.sessionGapExceeded(tconv, pmsg) {
		t.Fatal("topic sessions should never trigger")
	}
}

// TestP2PSharedSessionMode: config sessionMode=shared collapses p2p @
// messages into the shared session (no topics), and /mode works in p2p
// without an admin requirement.
func TestP2PSharedSessionMode(t *testing.T) {
	b, fake := gateBridge(t)
	b.cfg.SessionMode = "shared"

	p2pMsg := func(id, text string, mentions []feishu.Mention) *feishu.Message {
		content, _ := json.Marshal(map[string]string{"text": text})
		return &feishu.Message{
			MessageID: id, ChatID: "oc_p2p_chat", ChatType: "p2p",
			SenderOpenID: "ou_owner", SenderType: "user", MsgType: "text",
			Content: string(content), Mentions: mentions,
		}
	}
	botMention := []feishu.Mention{{Key: "@_user_1", OpenID: "ou_bot", MentionedType: "bot"}}

	b.handleMessage(p2pMsg("om_p2p_s1", "@_user_1 帮我做个事", botMention))
	if b.lookupConversation("p2p:ou_owner") == nil {
		t.Fatal("p2p shared mode should use the shared session")
	}
	if b.lookupConversation("p2p:ou_owner:thread:om_p2p_s1") != nil {
		t.Fatal("p2p shared mode must not create a topic session")
	}
	waitReplyCount(t, fake, 1)
	fake.mu.Lock()
	reply := fake.replyBody[len(fake.replyBody)-1]
	fake.mu.Unlock()
	if strings.Contains(reply, `"reply_in_thread":true`) || strings.Contains(reply, "创建话题") {
		t.Fatalf("p2p shared mode reply should be plain without topic hint: %s", reply)
	}

	// /mode works in p2p without an admin requirement and restores topics.
	b.handleMessage(p2pMsg("om_p2p_mode", "/mode topic", nil))
	if mode, _ := b.replyModes.SessionMode("oc_p2p_chat"); mode != "topic" {
		t.Fatalf("p2p /mode topic persisted %q", mode)
	}
	b.handleMessage(p2pMsg("om_p2p_s2", "@_user_1 再来一件事", botMention))
	if b.lookupConversation("p2p:ou_owner:thread:om_p2p_s2") == nil {
		t.Fatal("p2p topic mode should create a topic session for @ mentions")
	}
}
