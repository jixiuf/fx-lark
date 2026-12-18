package bridge

import (
	"context"
	"encoding/base64"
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
	if got := topicHint(&feishu.Message{ChatType: "p2p"}); got != "" {
		t.Fatalf("p2p should have no hint, got %q", got)
	}
	if got := topicHint(&feishu.Message{ChatType: "group", ThreadID: "om_t"}); got != "" {
		t.Fatalf("thread reply should have no hint, got %q", got)
	}
	if got := topicHint(&feishu.Message{ChatType: "group", RootID: "om_r"}); got != "" {
		t.Fatalf("quoted reply should have no hint, got %q", got)
	}
	if got := topicHint(&feishu.Message{ChatType: "group", ParentID: "om_p"}); got != "" {
		t.Fatalf("nested reply should have no hint, got %q", got)
	}
	if got := topicHint(&feishu.Message{ChatType: "group"}); got == "" || !strings.Contains(got, "创建话题") {
		t.Fatalf("bare mention should get hint, got %q", got)
	}
	if got := topicHint(nil); got != "" {
		t.Fatalf("nil message should have no hint, got %q", got)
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
	// P2P never.
	if b.replyInThread(ctx, &feishu.Message{ChatType: "p2p", ChatID: "oc_p2p"}) {
		t.Fatal("p2p should not force reply_in_thread")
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
