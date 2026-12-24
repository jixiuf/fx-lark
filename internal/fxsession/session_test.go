package fxsession

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"fx-lark/internal/state"
)

// TestParagraphBreakBeforeMessageChange pins the streamed-text paragraph
// rule: chunks of the same ACP message pass through unchanged, while the
// first chunk of a new message id gets a blank line before it so Feishu card
// markdown cannot collapse fx's own single-line-break texts into the
// previous line.
func TestParagraphBreakBeforeMessageChange(t *testing.T) {
	sess := New("p2p:ou_breaks", "", "", "", nil, nil, nil)
	var got []string
	sess.turnMu.Lock()
	sess.active = &activeTurn{onChunk: func(s string) { got = append(got, s) }}
	sess.turnMu.Unlock()

	cases := []struct {
		messageID string
		text      string
		want      string
	}{
		{"m1", "第一句。", "第一句。"},
		{"m1", "第二句。", "第二句。"},
		{"m2", "失败原因。", "\n\n失败原因。"},
		{"m2", "\n已重试。", "\n已重试。"},
		{"m3", "\n\n已恢复。", "\n\n已恢复。"},
		{"", "无 id 的文本。", "无 id 的文本。"},
	}
	for _, c := range cases {
		sess.handleUpdate(SessionUpdate{
			SessionUpdate: "agent_message_chunk",
			MessageID:     c.messageID,
			Content:       ContentBlock{Type: "text", Text: c.text},
		})
	}
	if len(got) != len(cases) {
		t.Fatalf("chunks = %#v", got)
	}
	for i, c := range cases {
		if got[i] != c.want {
			t.Fatalf("chunk %d = %q, want %q", i, got[i], c.want)
		}
	}
}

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
	sess.CapabilityPlanKey = "restricted-plan"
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

func TestConnectRejectsSavedSessionFromDifferentCapabilityPlan(t *testing.T) {
	fxBin, err := exec.LookPath("fx")
	if err != nil {
		t.Skip("fx binary not in PATH")
	}
	workspace := t.TempDir()
	store, err := state.Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	first := New("p2p:ou_plan", workspace, fxBin, "auto", store, t.Logf, t.Logf)
	first.CapabilityPlanKey = "admin-plan"
	if err := first.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	adminSession := first.Status().SessionID
	first.Close()

	second := New("p2p:ou_plan", workspace, fxBin, "auto", store, t.Logf, t.Logf)
	second.CapabilityPlanKey = "restricted-plan"
	defer second.Close()
	if err := second.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	if got := second.Status().SessionID; got == "" || got == adminSession {
		t.Fatalf("session after plan change = %q, old admin session = %q", got, adminSession)
	}
	if got := store.Get("p2p:ou_plan").CapabilityPlanKey; got != "restricted-plan" {
		t.Fatalf("saved plan key = %q", got)
	}
}

func TestParseSetupResultTracksProviderOptions(t *testing.T) {
	sess := New("p2p:ou_opts", "", "", "", nil, nil, nil)
	raw := json.RawMessage(`{"sessionId":"ses_1","configOptions":[
		{"id":"model","name":"Model","type":"select","currentValue":"glm-5.3-flash","options":[{"value":"glm-5.3-flash","name":"glm-5.3-flash"},{"value":"glm-5.4","name":"glm-5.4"}]},
		{"id":"provider","name":"Provider","type":"select","currentValue":"gateway","options":[
			{"value":"gateway","name":"gateway"},
			{"value":"google","name":"google"},
			{"value":"codex","name":"codex"}
		]}
	]}`)
	sess.parseSetupResult(raw, "")
	st := sess.Status()
	if st.SessionID != "ses_1" || st.Model != "glm-5.3-flash" || st.Provider != "gateway" {
		t.Fatalf("status = %#v", st)
	}
	want := []Choice{{"gateway", "gateway"}, {"google", "google"}, {"codex", "codex"}}
	if len(st.Providers) != len(want) {
		t.Fatalf("providers = %#v", st.Providers)
	}
	for i, choice := range st.Providers {
		if choice != want[i] {
			t.Fatalf("providers[%d] = %#v, want %#v", i, choice, want[i])
		}
	}
	wantModels := []Choice{{"glm-5.3-flash", "glm-5.3-flash"}, {"glm-5.4", "glm-5.4"}}
	if len(st.Models) != len(wantModels) {
		t.Fatalf("models = %#v", st.Models)
	}
	for i, choice := range st.Models {
		if choice != wantModels[i] {
			t.Fatalf("models[%d] = %#v, want %#v", i, choice, wantModels[i])
		}
	}
}

func TestParseSetupResultRefreshesAfterProviderSwitch(t *testing.T) {
	sess := New("p2p:ou_switch", "", "", "", nil, nil, nil)
	sess.parseSetupResult(json.RawMessage(`{"sessionId":"ses_1","configOptions":[
		{"id":"model","currentValue":"m1","options":[]},
		{"id":"provider","currentValue":"gateway","options":[{"value":"gateway","name":"gateway"},{"value":"google","name":"google"}]}
	]}`), "")
	// A session/set_config_option reply carries only the refreshed
	// configOptions; the session id must survive the refresh.
	sess.parseSetupResult(json.RawMessage(`{"configOptions":[
		{"id":"model","currentValue":"gemini-3-pro","options":[]},
		{"id":"provider","currentValue":"google","options":[{"value":"gateway","name":"gateway"},{"value":"google","name":"google"}]}
	]}`), "ses_1")
	st := sess.Status()
	if st.SessionID != "ses_1" {
		t.Fatalf("session id = %q, want ses_1", st.SessionID)
	}
	if st.Provider != "google" || st.Model != "gemini-3-pro" {
		t.Fatalf("provider/model = %q/%q, want google/gemini-3-pro", st.Provider, st.Model)
	}
	if len(st.Providers) != 2 {
		t.Fatalf("providers = %#v", st.Providers)
	}
}

// TestDropUnsupportedPreferredModel pins the guard against HTTP 400 Unknown
// Model: a preferred model the settled provider does not offer is dropped in
// favor of the provider's own default, and kept when offered or when the
// session exposes no picker at all.
func TestDropUnsupportedPreferredModel(t *testing.T) {
	sess := New("p2p:ou_drop", "", "", "", nil, nil, nil)
	sess.procMu.Lock()
	defer sess.procMu.Unlock()

	seed := func(provider string, models []Choice, preferred string) {
		sess.provider = provider
		sess.models = models
		sess.chosenModel = preferred
	}

	seed("gateway", []Choice{{"glm-5.3-flash", "glm-5.3-flash"}}, "glm-5.3-flash")
	sess.dropUnsupportedPreferredModel()
	if sess.chosenModel != "glm-5.3-flash" {
		t.Fatalf("offered model dropped: %q", sess.chosenModel)
	}

	seed("gateway", []Choice{{"glm-5.3-flash", "glm-5.3-flash"}}, "deepseek-v4-pro")
	sess.dropUnsupportedPreferredModel()
	if sess.chosenModel != "" {
		t.Fatalf("unsupported model kept: %q", sess.chosenModel)
	}

	seed("gateway", nil, "glm-5.3-flash")
	sess.dropUnsupportedPreferredModel()
	if sess.chosenModel != "glm-5.3-flash" {
		t.Fatalf("model dropped without a picker: %q", sess.chosenModel)
	}
}

// TestProviderChoiceSurvivesReset pins the /new semantics of /provider: the
// choice is carried in memory across Reset (the Session keeps it; the bridge
// recomputes it from its chat-/app-level settings at conversation creation),
// and ensureProc re-applies it to the fresh fx session. It switches to the
// provider already active so no credentials or catalog fetches are involved.
func TestProviderChoiceSurvivesReset(t *testing.T) {
	fxBin, err := exec.LookPath("fx")
	if err != nil {
		t.Skip("fx binary not in PATH")
	}
	const key = "p2p:ou_provider_reset"
	store, err := state.Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	sess := New(key, t.TempDir(), fxBin, "auto", store, t.Logf, t.Logf)
	defer sess.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	if err := sess.Connect(ctx); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	current := sess.Status().Provider
	if current == "" {
		t.Fatal("fx reported no current provider")
	}
	if err := sess.SetProvider(ctx, current); err != nil {
		t.Fatalf("SetProvider: %v", err)
	}
	if got := sess.PreferredProvider(); got != current {
		t.Fatalf("PreferredProvider after SetProvider = %q, want %q", got, current)
	}

	// /new: the fx session id is dropped, the choice must survive.
	sess.Reset(ctx)
	if got := sess.PreferredProvider(); got != current {
		t.Fatalf("PreferredProvider after Reset = %q, want %q", got, current)
	}
	if err := sess.Connect(ctx); err != nil {
		t.Fatalf("Connect after Reset: %v", err)
	}
	if got := sess.Status().Provider; got != current {
		t.Fatalf("provider after Reset = %q, want %q", got, current)
	}
}

// TestModelChoiceSurvivesReset pins the /new semantics of /model: like the
// provider choice, the model choice is carried across Reset and re-applied to
// the fresh fx session. It switches to the model already active so no
// capability or catalog work is involved.
func TestModelChoiceSurvivesReset(t *testing.T) {
	fxBin, err := exec.LookPath("fx")
	if err != nil {
		t.Skip("fx binary not in PATH")
	}
	const key = "p2p:ou_model_reset"
	store, err := state.Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	sess := New(key, t.TempDir(), fxBin, "auto", store, t.Logf, t.Logf)
	defer sess.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	if err := sess.Connect(ctx); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	current := sess.Status().Model
	if current == "" {
		t.Fatal("fx reported no current model")
	}
	if err := sess.SetModel(ctx, current); err != nil {
		t.Fatalf("SetModel: %v", err)
	}
	if got := sess.PreferredModel(); got != current {
		t.Fatalf("PreferredModel after SetModel = %q, want %q", got, current)
	}

	// /new: the fx session id is dropped, the choice must survive.
	sess.Reset(ctx)
	if got := sess.PreferredModel(); got != current {
		t.Fatalf("PreferredModel after Reset = %q, want %q", got, current)
	}
	if err := sess.Connect(ctx); err != nil {
		t.Fatalf("Connect after Reset: %v", err)
	}
	if got := sess.Status().Model; got != current {
		t.Fatalf("model after Reset = %q, want %q", got, current)
	}
}
