package bridge

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"fx-lark/internal/feishu"
)

func TestIsSlashCommandIncludesProvider(t *testing.T) {
	for _, text := range []string{"/provider", "/Provider", "/provider google", "  /provider  ", "/model", "/model glm-5.4", "/model clear"} {
		if !isSlashCommand(text) {
			t.Fatalf("isSlashCommand(%q) = false", text)
		}
	}
	for _, text := range []string{"/providerfoo", "/providers", "provider", "/modelfoo", "/models"} {
		if isSlashCommand(text) {
			t.Fatalf("isSlashCommand(%q) = true", text)
		}
	}
}

// newProviderTestBridge skips without an fx binary: the provider command talks
// to a real `fx acp` process for its config options.
func newProviderTestBridge(t *testing.T) (*Bridge, *fakeFeishu) {
	t.Helper()
	if _, err := exec.LookPath("fx"); err != nil {
		t.Skip("fx binary not in PATH")
	}
	b, _, fake := newTestBridge(t)
	b.rootCtx, b.cancelRoot = context.WithCancel(context.Background())
	t.Cleanup(func() {
		b.cancelRoot()
		b.wg.Wait()
	})
	return b, fake
}

func waitReplyContaining(t *testing.T, fake *fakeFeishu, timeout time.Duration, substrings ...string) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		fake.mu.Lock()
		bodies := append([]string(nil), fake.replyBody...)
		fake.mu.Unlock()
		for _, body := range bodies {
			matched := true
			for _, sub := range substrings {
				if !strings.Contains(body, sub) {
					matched = false
					break
				}
			}
			if matched {
				return body
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for a reply containing %v; got %d reply(ies): %v", substrings, len(bodies), bodies)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestProviderCommandShowsCurrent(t *testing.T) {
	b, fake := newProviderTestBridge(t)
	key := "p2p:ou_provider"
	b.getConversation(key, "oc_provider", b.planForChat("oc_provider"))

	b.handleMessage(&feishu.Message{
		MessageID:    "om_provider_show",
		ChatID:       "oc_provider",
		ChatType:     "p2p",
		SenderOpenID: "ou_provider",
		SenderType:   "user",
		MsgType:      "text",
		Content:      `{"text":"/provider"}`,
	})

	reply := waitReplyContaining(t, fake, 120*time.Second, "当前 provider")
	if !strings.Contains(reply, "当前模型：") {
		t.Fatalf("reply missing model line: %s", reply)
	}
	if !strings.Contains(reply, "可用 provider：") {
		t.Fatalf("reply missing provider choices: %s", reply)
	}
}

func TestProviderCommandSwitchesProvider(t *testing.T) {
	b, fake := newProviderTestBridge(t)
	key := "p2p:ou_provider_switch"
	conv := b.getConversation(key, "oc_provider", b.planForChat("oc_provider"))
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	if err := conv.sess.Connect(ctx); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	current := conv.sess.Status().Provider
	if current == "" {
		t.Fatal("fx reported no current provider")
	}

	// Switching to the provider already active is a no-op on fx's side: it
	// never touches credentials or the model catalog, so the test stays
	// deterministic without a sign-in.
	b.handleMessage(&feishu.Message{
		MessageID:    "om_provider_switch",
		ChatID:       "oc_provider",
		ChatType:     "p2p",
		SenderOpenID: "ou_provider",
		SenderType:   "user",
		MsgType:      "text",
		Content:      fmt.Sprintf(`{"text":"/provider %s"}`, current),
	})

	waitReplyContaining(t, fake, 120*time.Second, "已切换 provider")
	if conv.sess.Status().SessionID == "" {
		t.Fatal("fx session lost after provider switch")
	}
}

// TestProviderChatLevelPersistence pins the default scope of /provider: the
// choice is persisted per chat and feeds every new session of that chat —
// including conversations created after the switch. No live fx call is
// asserted: without a connected session the name validation is skipped and
// the worker's switch attempt may fail on its own.
func TestProviderChatLevelPersistence(t *testing.T) {
	b, _ := newProviderTestBridge(t)
	const key = "p2p:ou_chatlevel"
	const chatID = "oc_chatlevel"
	b.getConversation(key, chatID, b.planForChat(chatID))

	b.handleMessage(&feishu.Message{
		MessageID:    "om_provider_chat",
		ChatID:       chatID,
		ChatType:     "p2p",
		SenderOpenID: "ou_chatlevel",
		SenderType:   "user",
		MsgType:      "text",
		Content:      `{"text":"/provider some-provider"}`,
	})

	if provider, set := b.chatProvider(chatID); !set || provider != "some-provider" {
		t.Fatalf("chat provider = %q set=%v, want some-provider set=true", provider, set)
	}
	if got := b.lookupConversation(key).sess.PreferredProvider(); got != "some-provider" {
		t.Fatalf("preferred provider = %q, want some-provider", got)
	}
	// A conversation created after the switch starts on the chat-level choice.
	created := b.getConversation("p2p:ou_chatlevel:thread:om_t1", chatID, b.planForChat(chatID))
	if got := created.sess.PreferredProvider(); got != "some-provider" {
		t.Fatalf("later conversation preferred provider = %q, want some-provider", got)
	}

	// /provider clear drops the chat-level choice.
	b.handleMessage(&feishu.Message{
		MessageID:    "om_provider_clear",
		ChatID:       chatID,
		ChatType:     "p2p",
		SenderOpenID: "ou_chatlevel",
		SenderType:   "user",
		MsgType:      "text",
		Content:      `{"text":"/provider clear"}`,
	})
	if _, set := b.chatProvider(chatID); set {
		t.Fatal("chat provider should be cleared")
	}
	if got := b.lookupConversation(key).sess.PreferredProvider(); got != "" {
		t.Fatalf("preferred provider after clear = %q, want empty", got)
	}
}

// TestProviderGlobalRequiresAdmin pins the app-level gate: without an admin
// the global form is refused and nothing is persisted.
func TestProviderGlobalRequiresAdmin(t *testing.T) {
	b, fake := newProviderTestBridge(t)
	const chatID = "oc_global"

	b.handleMessage(&feishu.Message{
		MessageID:    "om_provider_global",
		ChatID:       chatID,
		ChatType:     "group",
		SenderOpenID: "ou_plain",
		SenderType:   "user",
		MsgType:      "text",
		Content:      `{"text":"/provider global some-provider"}`,
	})

	reply := waitReplyContaining(t, fake, 10*time.Second, "仅管理员可调整 app 级 provider")
	if _, set := b.appProvider(); set {
		t.Fatalf("app provider persisted without admin: %q", reply)
	}

	// With an admin the app-level default is persisted and reaches
	// conversations created afterwards (no chat-level choice in the way).
	b.cfg.Admins = []string{"ou_admin"}
	b.handleMessage(&feishu.Message{
		MessageID:    "om_provider_global_admin",
		ChatID:       chatID,
		ChatType:     "group",
		SenderOpenID: "ou_admin",
		SenderType:   "user",
		MsgType:      "text",
		Content:      `{"text":"/provider global some-provider"}`,
	})
	if provider, set := b.appProvider(); !set || provider != "some-provider" {
		t.Fatalf("app provider = %q set=%v, want some-provider set=true", provider, set)
	}
	created := b.getConversation("group:"+chatID+":thread:om_t2", chatID, b.planForChat(chatID))
	if got := created.sess.PreferredProvider(); got != "some-provider" {
		t.Fatalf("conversation preferred provider = %q, want some-provider", got)
	}

	// A chat-level choice wins over the app-level default.
	if err := b.replyModes.SetProvider(chatID, "chat-provider"); err != nil {
		t.Fatalf("SetProvider: %v", err)
	}
	created2 := b.getConversation("group:"+chatID+":thread:om_t3", chatID, b.planForChat(chatID))
	if got := created2.sess.PreferredProvider(); got != "chat-provider" {
		t.Fatalf("chat choice ignored app default: %q, want chat-provider", got)
	}
}

// TestModelChatLevelPersistence pins the default scope of /model: the choice
// is persisted per chat and feeds every new session of that chat — including
// conversations created after the switch.
func TestModelChatLevelPersistence(t *testing.T) {
	b, _ := newProviderTestBridge(t)
	const key = "p2p:ou_modellevel"
	const chatID = "oc_modellevel"
	b.getConversation(key, chatID, b.planForChat(chatID))

	b.handleMessage(&feishu.Message{
		MessageID:    "om_model_chat",
		ChatID:       chatID,
		ChatType:     "p2p",
		SenderOpenID: "ou_modellevel",
		SenderType:   "user",
		MsgType:      "text",
		Content:      `{"text":"/model some-model"}`,
	})

	if model, set := b.chatModel(chatID); !set || model != "some-model" {
		t.Fatalf("chat model = %q set=%v, want some-model set=true", model, set)
	}
	if got := b.lookupConversation(key).sess.PreferredModel(); got != "some-model" {
		t.Fatalf("preferred model = %q, want some-model", got)
	}
	created := b.getConversation("p2p:ou_modellevel:thread:om_t1", chatID, b.planForChat(chatID))
	if got := created.sess.PreferredModel(); got != "some-model" {
		t.Fatalf("later conversation preferred model = %q, want some-model", got)
	}

	// /model clear drops the chat-level choice.
	b.handleMessage(&feishu.Message{
		MessageID:    "om_model_clear",
		ChatID:       chatID,
		ChatType:     "p2p",
		SenderOpenID: "ou_modellevel",
		SenderType:   "user",
		MsgType:      "text",
		Content:      `{"text":"/model clear"}`,
	})
	if _, set := b.chatModel(chatID); set {
		t.Fatal("chat model should be cleared")
	}
	if got := b.lookupConversation(key).sess.PreferredModel(); got != "" {
		t.Fatalf("preferred model after clear = %q, want empty", got)
	}
}

// TestModelGlobalRequiresAdmin pins the app-level gate of /model: without an
// admin the global form is refused and nothing is persisted.
func TestModelGlobalRequiresAdmin(t *testing.T) {
	b, fake := newProviderTestBridge(t)
	const chatID = "oc_model_global"

	b.handleMessage(&feishu.Message{
		MessageID:    "om_model_global",
		ChatID:       chatID,
		ChatType:     "group",
		SenderOpenID: "ou_plain",
		SenderType:   "user",
		MsgType:      "text",
		Content:      `{"text":"/model global some-model"}`,
	})

	waitReplyContaining(t, fake, 10*time.Second, "仅管理员可调整 app 级 模型")
	if _, set := b.appModel(); set {
		t.Fatal("app model persisted without admin")
	}

	// With an admin the app-level default is persisted and reaches
	// conversations created afterwards (no chat-level choice in the way).
	b.cfg.Admins = []string{"ou_admin"}
	b.handleMessage(&feishu.Message{
		MessageID:    "om_model_global_admin",
		ChatID:       chatID,
		ChatType:     "group",
		SenderOpenID: "ou_admin",
		SenderType:   "user",
		MsgType:      "text",
		Content:      `{"text":"/model global some-model"}`,
	})
	if model, set := b.appModel(); !set || model != "some-model" {
		t.Fatalf("app model = %q set=%v, want some-model set=true", model, set)
	}
	created := b.getConversation("group:"+chatID+":thread:om_t2", chatID, b.planForChat(chatID))
	if got := created.sess.PreferredModel(); got != "some-model" {
		t.Fatalf("conversation preferred model = %q, want some-model", got)
	}

	// A chat-level choice wins over the app-level default.
	if err := b.replyModes.SetModel(chatID, "chat-model"); err != nil {
		t.Fatalf("SetModel: %v", err)
	}
	created2 := b.getConversation("group:"+chatID+":thread:om_t3", chatID, b.planForChat(chatID))
	if got := created2.sess.PreferredModel(); got != "chat-model" {
		t.Fatalf("chat choice ignored app default: %q, want chat-model", got)
	}
}

// TestModelCommandSwitchesModel exercises the live model switch through real
// fx with a no-op (the model already active), like the provider switch test.
func TestModelCommandSwitchesModel(t *testing.T) {
	b, fake := newProviderTestBridge(t)
	key := "p2p:ou_model_switch"
	conv := b.getConversation(key, "oc_provider", b.planForChat("oc_provider"))
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	if err := conv.sess.Connect(ctx); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	current := conv.sess.Status().Model
	if current == "" {
		t.Fatal("fx reported no current model")
	}

	b.handleMessage(&feishu.Message{
		MessageID:    "om_model_switch",
		ChatID:       "oc_provider",
		ChatType:     "p2p",
		SenderOpenID: "ou_model",
		SenderType:   "user",
		MsgType:      "text",
		Content:      fmt.Sprintf(`{"text":"/model %s"}`, current),
	})

	waitReplyContaining(t, fake, 120*time.Second, "已切换 模型")
	if conv.sess.Status().SessionID == "" {
		t.Fatal("fx session lost after model switch")
	}
}

// TestResetDropsUnsupportedChatModel pins the /new repair for HTTP 400
// Unknown Model: a chat-level model choice the fresh session's provider does
// not offer is dropped in memory AND removed from the persisted chat choice,
// so the provider's own default model applies instead. Uses a model id no
// real catalog offers, so no credential-dependent switch is involved.
func TestResetDropsUnsupportedChatModel(t *testing.T) {
	b, _ := newProviderTestBridge(t)
	const key = "p2p:ou_model_drop"
	const chatID = "oc_model_drop"
	conv := b.getConversation(key, chatID, b.planForChat(chatID))
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	if err := conv.sess.Connect(ctx); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	const bogus = "definitely-not-a-model-xyz"
	if err := b.replyModes.SetModel(chatID, bogus); err != nil {
		t.Fatalf("SetModel: %v", err)
	}
	conv.sess.SetPreferredModel(bogus)

	if err := b.resetConversationSession(context.Background(), conv); err != nil {
		t.Fatalf("resetConversationSession: %v", err)
	}
	if got := conv.sess.PreferredModel(); got != "" {
		t.Fatalf("preferred model after /new = %q, want dropped", got)
	}
	if _, set := b.chatModel(chatID); set {
		t.Fatal("unsupported chat model should be cleared from the store")
	}
	// The session itself must have fallen back to a model its provider offers.
	st := conv.sess.Status()
	offered := false
	for _, choice := range st.Models {
		if choice.Value == st.Model {
			offered = true
			break
		}
	}
	if !offered {
		t.Fatalf("session model %q is not offered by provider %s", st.Model, st.Provider)
	}
}
