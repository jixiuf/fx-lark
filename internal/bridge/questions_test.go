package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"fx-lark/internal/ask"
	"fx-lark/internal/card"
	"fx-lark/internal/config"
	"fx-lark/internal/feishu"
	"fx-lark/internal/fxsession"
	"fx-lark/internal/reply"
	"fx-lark/internal/state"
)

type fakeFeishu struct {
	mu            sync.Mutex
	cardCreates   int
	cardUpdates   int
	replies       int
	replyBody     []string
	lastCard      map[string]any
	kitCard       string   // last full CardKit card pushed via UpdateCard
	streamContent string   // last element content push
	elementPushes []string // element ids of every element content push
	deletes       []string
}

func startFakeFeishu(t *testing.T) (*httptest.Server, *fakeFeishu) {
	t.Helper()
	f := &fakeFeishu{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/tenant_access_token/internal"):
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/cardkit/v1/cards"):
			f.cardCreates++
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"card_id": fmt.Sprintf("card_%d", f.cardCreates)}})
		case r.Method == http.MethodPatch && strings.Contains(r.URL.Path, "/im/v1/messages/"):
			f.cardUpdates++
			var body struct {
				Content string `json:"content"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			_ = json.Unmarshal([]byte(body.Content), &f.lastCard)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{}})
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/im/v1/messages/"):
			f.deletes = append(f.deletes, strings.TrimPrefix(r.URL.Path, "/open-apis/im/v1/messages/"))
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{}})
		case r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/cardkit/v1/cards/"):
			f.cardUpdates++
			if strings.Contains(r.URL.Path, "/elements/") {
				// CardKit element content push (PutElementContent): record the
				// element id so tests can assert no push targets a trailing
				// element CardKit never registered.
				f.elementPushes = append(f.elementPushes, strings.TrimSuffix(strings.SplitAfter(r.URL.Path, "/elements/")[1], "/content"))
				var body struct {
					Content string `json:"content"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				f.streamContent = body.Content
			} else {
				var body struct {
					Card struct {
						Data string `json:"data"`
					} `json:"card"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				f.kitCard = body.Card.Data
				_ = json.Unmarshal([]byte(body.Card.Data), &f.lastCard)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{}})
		case strings.HasSuffix(r.URL.Path, "/reply"):
			f.replies++
			raw, _ := io.ReadAll(r.Body)
			f.replyBody = append(f.replyBody, string(raw))
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"message_id": fmt.Sprintf("om_out_%d", f.replies)}})
		case r.Method == http.MethodGet && r.URL.Path == "/open-apis/im/v1/messages/om_parent":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				"items": []any{map[string]any{
					"message_id": "om_parent",
					"msg_type":   "text",
					"body":       map[string]any{"content": `{"text":"被引用的原文"}`},
				}},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/open-apis/im/v1/messages" && r.URL.Query().Get("container_id_type") == "thread":
			threadID := r.URL.Query().Get("container_id")
			items := []any{map[string]any{
				"message_id": "om_thread_root",
				"msg_type":   "text",
				"body":       map[string]any{"content": fmt.Sprintf(`{"text":"这是%s 的第1 条消息"}`, threadID)},
			}}
			if threadID == "omt_missed" {
				items = []any{
					map[string]any{"message_id": "om_m_root", "root_id": "om_m_root", "msg_type": "text", "create_time": "1000", "sender": map[string]any{"id": "ou_alice", "sender_type": "user"}, "body": map[string]any{"content": `{"text":"话题开头"}`}},
					map[string]any{"message_id": "om_m_1", "root_id": "om_m_root", "msg_type": "text", "create_time": "2000", "sender": map[string]any{"id": "ou_alice", "sender_type": "user"}, "body": map[string]any{"content": `{"text":"已处理的闲聊"}`}},
					map[string]any{"message_id": "om_m_2", "root_id": "om_m_root", "msg_type": "text", "create_time": "3000", "sender": map[string]any{"id": "ou_bot", "sender_type": "app"}, "body": map[string]any{"content": `{"text":"机器人的回复"}`}},
					map[string]any{"message_id": "om_m_3", "root_id": "om_m_root", "msg_type": "text", "create_time": "4000", "sender": map[string]any{"id": "ou_bob", "sender_type": "user"}, "body": map[string]any{"content": `{"text":"错过的闲聊"}`}},
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": items}})
		case r.Method == http.MethodGet && r.URL.Path == "/open-apis/im/v1/messages/om_topic_root":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				"items": []any{map[string]any{
					"message_id": "om_topic_root",
					"msg_type":   "text",
					"body":       map[string]any{"content": `{"text":"这是话题B 的第1 条消息"}`},
				}},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/open-apis/im/v1/messages/om_thread_root":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				"items": []any{map[string]any{
					"message_id": "om_thread_root",
					"msg_type":   "text",
					"body":       map[string]any{"content": `{"text":"这是话题A 的第1 条消息"}`},
				}},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/open-apis/im/v1/messages/om_merge_quote":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				"items": []any{
					map[string]any{"message_id": "om_merge_quote", "msg_type": "merge_forward", "body": map[string]any{"content": `{"content":"[Merged and Forwarded Message]"}`}},
					map[string]any{"message_id": "om_m1", "upper_message_id": "om_merge_quote", "msg_type": "text", "body": map[string]any{"content": `{"text":"第一条消息"}`}},
					map[string]any{"message_id": "om_m2", "upper_message_id": "om_merge_quote", "msg_type": "image", "body": map[string]any{"content": `{"image_key":"img_merge"}`}},
				},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/open-apis/im/v1/messages/om_quote_img":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				"items": []any{map[string]any{
					"message_id": "om_quote_img",
					"msg_type":   "image",
					"body":       map[string]any{"content": `{"image_key":"img_quote"}`},
				}},
			}})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/open-apis/im/v1/chats/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				"chat_id":            strings.TrimPrefix(r.URL.Path, "/open-apis/im/v1/chats/"),
				"name":               "Agent Event 3bfadcbd",
				"chat_mode":          "group",
				"group_message_type": "chat",
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/open-apis/im/v1/messages/om_card":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				"items": []any{map[string]any{
					"message_id": "om_card",
					"msg_type":   "interactive",
					"body":       map[string]any{"content": `{"title":"回复","elements":[[{"tag":"text","text":"请升级至最新版本客户端，以查看内容"}]]}`},
				}},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/open-apis/im/v1/messages/om_file/resources/file_key":
			if r.URL.Query().Get("type") != "file" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte("hello file"))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/resources/"):
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("PNGDATA"))
		case strings.HasSuffix(r.URL.Path, "/reply"):
			f.replies++
			raw, _ := io.ReadAll(r.Body)
			f.replyBody = append(f.replyBody, string(raw))
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"message_id": fmt.Sprintf("om_out_%d", f.replies)}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{}})
		}
	}))
	t.Cleanup(srv.Close)
	return srv, f
}

func newTestBridge(t *testing.T) (*Bridge, *conversation, *fakeFeishu) {
	t.Helper()
	apiSrv, fake := startFakeFeishu(t)
	store, err := state.Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Workspace:          t.TempDir(),
		QuestionTimeoutSec: 60,
		ReactEmoji:         "none",
		FXBin:              "fx",
	}
	// Keep every persisted file (state.json, replymodes.toml, bypasses.toml)
	// inside the test's temp dir: without this the derived reply-mode path
	// would land in the real ~/.fx-lark.
	t.Setenv("FX_LARK_STATE_PATH", filepath.Join(t.TempDir(), "state.json"))
	fc := feishu.NewClient("app", "secret", apiSrv.URL)
	b := New(cfg, fc, store, log.New(io.Discard, "", 0))
	if _, err := b.ensureQuestionServer(); err != nil {
		t.Fatal(err)
	}
	// Production conversations always carry a session (getConversation builds
	// one); the fixture must not break that invariant — propagation walks
	// every conversation and touches its session.
	conv := &conversation{
		key:    "p2p:ou_1",
		chatID: "oc_1",
		sess:   fxsession.New("p2p:ou_1", cfg.Workspace, cfg.FXBin, "auto", store, t.Logf, t.Logf),
	}
	conv.feishuMCP.Store(true)
	conv.setReplyTarget("om_in")
	actor := newConversationActor(b, conv)
	actor.active = &activeOperation{
		token: turnToken{ID: 1}, job: job{kind: jobPrompt, msg: &feishu.Message{MessageID: "om_in"}},
		ctx: context.Background(), cancel: func() {},
	}
	actor.phase = phaseRunning
	actor.publishSnapshot()
	conv.actor = actor
	go actor.run()
	t.Cleanup(func() {
		actor.cancel()
		<-actor.done
	})
	b.convs[conv.key] = conv
	return b, conv, fake
}

func waitPending(t *testing.T, b *Bridge, key string) *pendingQuestion {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if p := b.pendingForKey(key); p != nil {
			return p
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("question did not become pending")
	return nil
}

func TestAskToolSingleSelectButton(t *testing.T) {
	b, conv, fake := newTestBridge(t)
	raw := json.RawMessage(`{"questions":[{"header":"部署","question":"选择方案？","options":[{"label":"蓝绿","description":"先切新环境"},{"label":"滚动"}]}]}`)
	resultCh := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		out, err := b.handleAskTool(context.Background(), conv.key, raw)
		if err != nil {
			errCh <- err
			return
		}
		resultCh <- out
	}()

	p := waitPending(t, b, conv.key)
	resp := b.handleQuestionCardAction(map[string]any{
		"action": card.ActionAnswer,
		"qid":    p.qid,
		"qi":     float64(0),
		"oi":     float64(1),
	}, "ou_answerer")
	if resp.Toast == nil || !strings.Contains(resp.Toast.Content, "滚动") {
		t.Fatalf("unexpected toast: %+v", resp.Toast)
	}
	if resp.Card == nil {
		t.Fatal("answer callback must return the updated card")
	}
	if body := cardJSONString(resp.Card.Data); !strings.Contains(body, "滚动") || strings.Contains(body, `"action":"fx_lark_answer"`) {
		t.Fatalf("updated card = %s", body)
	}
	select {
	case err := <-errCh:
		t.Fatal(err)
	case out := <-resultCh:
		if !strings.Contains(out, `"answer":"滚动"`) {
			t.Fatalf("result = %s", out)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ask tool did not finish")
	}
	if b.pendingForKey(conv.key) != nil {
		t.Fatal("pending question not cleared")
	}
	if fake.cardCreates != 0 || fake.replies != 1 {
		t.Fatalf("card calls: creates=%d replies=%d", fake.cardCreates, fake.replies)
	}
}

func TestAskToolMultiSelectToggleAndSubmit(t *testing.T) {
	b, conv, _ := newTestBridge(t)
	raw := json.RawMessage(`{"questions":[{"question":"选多项？","multiSelect":true,"options":[{"label":"A"},{"label":"B"},{"label":"C"}]}]}`)
	resultCh := make(chan string, 1)
	go func() {
		out, _ := b.handleAskTool(context.Background(), conv.key, raw)
		resultCh <- out
	}()

	p := waitPending(t, b, conv.key)
	first := b.handleQuestionCardAction(map[string]any{
		"action": card.ActionToggle,
		"qid":    p.qid,
		"oi":     float64(0),
	}, "ou_answerer")
	if first.Card == nil {
		t.Fatal("toggle callback must return the updated card")
	}
	firstBody := cardJSONString(first.Card.Data)
	if !strings.Contains(firstBody, "✅ A") || !strings.Contains(firstBody, "⬜ B") {
		t.Fatalf("toggle card did not mark A selected: %s", firstBody)
	}
	second := b.handleQuestionCardAction(map[string]any{
		"action": card.ActionToggle,
		"qid":    p.qid,
		"oi":     float64(2),
	}, "ou_answerer")
	if second.Card == nil {
		t.Fatal("second toggle must return the updated card")
	}
	secondBody := cardJSONString(second.Card.Data)
	if !strings.Contains(secondBody, "✅ A") || !strings.Contains(secondBody, "✅ C") || !strings.Contains(secondBody, "⬜ B") {
		t.Fatalf("second toggle card wrong: %s", secondBody)
	}
	submit := b.handleQuestionCardAction(map[string]any{
		"action": card.ActionSubmit,
		"qid":    p.qid,
	}, "ou_answerer")
	if submit.Toast == nil || !strings.Contains(submit.Toast.Content, "A、C") {
		t.Fatalf("submit toast = %+v", submit.Toast)
	}
	if submit.Card == nil {
		t.Fatal("submit must return final card")
	}
	if body := cardJSONString(submit.Card.Data); !strings.Contains(body, "A、C") {
		t.Fatalf("final card = %s", body)
	}
	select {
	case out := <-resultCh:
		if !strings.Contains(out, `"answer":"A、C"`) {
			t.Fatalf("result = %s", out)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ask tool did not finish")
	}
}

func cardJSONString(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

func TestAskToolTextReplyAndCancel(t *testing.T) {
	b, conv, fake := newTestBridge(t)
	raw := json.RawMessage(`{"questions":[{"question":"说说你的想法"}]}`)
	resultCh := make(chan string, 1)
	go func() {
		out, _ := b.handleAskTool(context.Background(), conv.key, raw)
		resultCh <- out
	}()
	p := waitPending(t, b, conv.key)
	if !b.resolvePending(p, "就用方案 B", false, "", "ou_answerer") {
		t.Fatal("resolvePending returned false")
	}
	select {
	case out := <-resultCh:
		if !strings.Contains(out, `"answer":"就用方案 B"`) {
			t.Fatalf("result = %s", out)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ask tool did not finish")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		fake.mu.Lock()
		updates := fake.cardUpdates
		fake.mu.Unlock()
		if updates > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("text answer did not patch the question card")
		}
		time.Sleep(time.Millisecond)
	}

	// Cancel path returns the sentinel.
	go func() {
		out, _ := b.handleAskTool(context.Background(), conv.key, raw)
		resultCh <- out
	}()
	p = waitPending(t, b, conv.key)
	cancelResp := b.handleQuestionCardAction(map[string]any{
		"action": card.ActionCancel,
		"qid":    p.qid,
	}, "ou_answerer")
	if cancelResp.Card == nil {
		t.Fatal("cancel callback must return the updated card")
	}
	select {
	case out := <-resultCh:
		if out != "(user cancelled the question)" {
			t.Fatalf("cancel result = %q", out)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancel did not finish")
	}
}

// waitDelete waits for the asynchronous question-card deletion to reach the
// fake feishu server and reports the deleted message ids.
func waitDelete(t *testing.T, fake *fakeFeishu) []string {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		fake.mu.Lock()
		got := append([]string(nil), fake.deletes...)
		fake.mu.Unlock()
		if len(got) > 0 {
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
	return nil
}

// TestQuestionRecordFormat: an answered ask_user question is recorded as one
// block for the streaming card of the running turn — question, every option
// listed with the chosen ones marked, then the answer. Sizing comes from the
// block element's text_size, not "#" syntax.
func TestQuestionRecordFormat(t *testing.T) {
	q := ask.Question{Header: "部署", Question: "选择方案？", Options: []ask.Option{{Label: "蓝绿"}, {Label: "滚动"}, {Label: "灰度"}}}
	note, body := questionRecord(q, "蓝绿")
	if note != "❓ 部署：选择方案？" || body != "- ☑️ 蓝绿\n- ☐ 滚动\n- ☐ 灰度\n✅ 回答：蓝绿" {
		t.Fatalf("record = %q / %q", note, body)
	}
	// Multi-select marks every chosen option; free-text answers list all
	// options unmarked.
	_, multi := questionRecord(q, "蓝绿、灰度")
	if !strings.Contains(multi, "- ☑️ 蓝绿") || !strings.Contains(multi, "- ☐ 滚动") || !strings.Contains(multi, "- ☑️ 灰度") {
		t.Fatalf("multi-select record = %q", multi)
	}
	note, body = questionRecord(ask.Question{Question: "补充信息？"}, "直接回复的文本")
	if note != "❓ 补充信息？" || !strings.Contains(body, "✅ 回答：直接回复的文本") {
		t.Fatalf("free-text record = %q / %q", note, body)
	}
}

// TestAnsweredQuestionMergedIntoStreamingCard: after the user answers an
// ask_user question (by text reply or card click), the Q&A block is appended
// onto the running turn's streaming card and the separate question card is
// deleted, so the thread keeps one card per turn.
func TestAnsweredQuestionMergedIntoStreamingCard(t *testing.T) {
	b, conv, fake := newTestBridge(t)

	// A running turn's streaming card (CardKit create + reply recorded by the
	// fake feishu server, tick patches pick up appended text).
	rep := reply.New(b.feishu, "om_in", conv.key, "run_test", true, false, t.Logf)
	rep.Start(context.Background())
	t.Cleanup(func() { rep.Finish(context.Background(), "", card.StatusStopped, "") })
	conv.activeRep.Store(rep)
	rep.Append("正在分析部署方案…")

	raw := json.RawMessage(`{"questions":[{"header":"部署","question":"选择方案？","options":[{"label":"蓝绿"},{"label":"滚动"}]}]}`)
	resultCh := make(chan string, 1)
	go func() {
		out, _ := b.handleAskTool(context.Background(), conv.key, raw)
		resultCh <- out
	}()
	p := waitPending(t, b, conv.key)
	if !b.resolvePending(p, "蓝绿", false, "", "ou_answerer") {
		t.Fatal("resolvePending returned false")
	}
	select {
	case out := <-resultCh:
		if !strings.Contains(out, `"answer":"蓝绿"`) {
			t.Fatalf("result = %s", out)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ask tool did not finish")
	}

	deleted := waitDelete(t, fake)
	if len(deleted) == 0 || deleted[0] != p.cardID {
		t.Fatalf("answered question card not deleted: %v (want %s)", deleted, p.cardID)
	}

	// The full-card block update eventually carries the Q&A record: question
	// (heading-2 sized), the option list and the answer.
	deadline := time.Now().Add(2 * time.Second)
	var last string
	for time.Now().Before(deadline) {
		fake.mu.Lock()
		last = fake.kitCard
		fake.mu.Unlock()
		if strings.Contains(last, "❓ 部署：选择方案？") && strings.Contains(last, "☑️ 蓝绿") && strings.Contains(last, "☐ 滚动") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(last, "❓ 部署：选择方案？") || !strings.Contains(last, "✅ 回答：蓝绿") || !strings.Contains(last, `"text_size":"heading-2"`) {
		t.Fatalf("streaming card missing Q&A record: %q", last)
	}
}

// TestCancelledQuestionCardKept: cancelled or timed-out questions keep their
// card in the cancelled state — nothing was answered, so nothing is merged or
// deleted.
func TestCancelledQuestionCardKept(t *testing.T) {
	b, conv, fake := newTestBridge(t)

	raw := json.RawMessage(`{"questions":[{"question":"选择方案？","options":[{"label":"蓝绿"}]}]}`)
	resultCh := make(chan string, 1)
	go func() {
		out, _ := b.handleAskTool(context.Background(), conv.key, raw)
		resultCh <- out
	}()
	p := waitPending(t, b, conv.key)
	b.resolvePending(p, "", true, "用户取消", "ou_answerer")
	<-resultCh

	if deleted := waitDelete(t, fake); len(deleted) != 0 {
		t.Fatalf("cancelled question card should not be deleted, got %v", deleted)
	}
}

func TestSessionGapActorQueuesTextUntilButton(t *testing.T) {
	b, conv, _ := newTestBridge(t)
	gapSec := 1
	b.cfg.SessionGapAskSec = &gapSec
	if err := b.store.Set(conv.key, state.Conversation{LastMsgID: "om_old", LastMsgAt: time.Now().Add(-time.Minute).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	actor := newConversationActor(b, conv)
	conv.actor = actor
	b.wg.Add(1)
	go func() { defer b.wg.Done(); actor.run() }()
	t.Cleanup(func() {
		b.cancelRoot()
		b.wg.Wait()
	})

	plan := b.planForMessage(conv.chatID, conv.key, "ou_1", false)
	first := b.promptJob(&feishu.Message{MessageID: "om_in", ChatID: conv.chatID, ChatType: "p2p", SenderOpenID: "ou_1", MsgType: "text"}, "第一条", plan)
	if got := actor.submit(context.Background(), first); !got.accepted {
		t.Fatalf("first admission = %+v", got)
	}
	deadline := time.Now().Add(2 * time.Second)
	for actor.status().Phase != phaseAwaitingGap && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	snapshot := actor.status()
	if snapshot.Phase != phaseAwaitingGap || snapshot.GapQID == "" {
		t.Fatalf("gap snapshot = %+v", snapshot)
	}

	second := b.promptJob(&feishu.Message{MessageID: "om_next", ChatID: conv.chatID, ChatType: "p2p", SenderOpenID: "ou_1", MsgType: "text"}, "顺便看一下这个", plan)
	if got := actor.submit(context.Background(), second); !got.accepted || got.action != "queued" {
		t.Fatalf("second admission = %+v", got)
	}
	if got := actor.status().Queued; got != 1 {
		t.Fatalf("queued = %d, want 1", got)
	}
	resp := b.handleGapCardAction(map[string]any{"action": card.ActionAnswer, "qid": snapshot.GapQID, "oi": 1}, "ou_other")
	if resp.Toast == nil || !strings.Contains(resp.Toast.Content, "只有发起者或管理员") {
		t.Fatalf("other user gap response = %+v", resp)
	}
	if actor.status().Phase != phaseAwaitingGap {
		t.Fatal("unauthorized gap action changed actor state")
	}
	resp = b.handleGapCardAction(map[string]any{"action": card.ActionAnswer, "qid": snapshot.GapQID, "oi": 1}, "ou_1")
	if resp.Toast == nil || !strings.Contains(resp.Toast.Content, "继续当前会话") {
		t.Fatalf("gap response = %+v", resp)
	}
}

func TestSessionGapStopEndsAwaitingTurn(t *testing.T) {
	b, conv, _ := newTestBridge(t)
	actor := newConversationActor(b, conv)
	conv.actor = actor
	actor.active = &activeOperation{token: turnToken{ID: 1}, job: job{kind: jobPrompt, msg: &feishu.Message{MessageID: "om_in"}}, ctx: context.Background(), cancel: func() {}}
	actor.gap = &gapState{qid: "gap_stop", token: actor.active.token}
	actor.phase = phaseAwaitingGap
	b.registerGap("gap_stop", actor)
	actor.publishSnapshot()
	b.wg.Add(1)
	go func() { defer b.wg.Done(); actor.run() }()
	t.Cleanup(func() {
		b.cancelRoot()
		b.wg.Wait()
	})

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if !actor.stop(ctx) {
		t.Fatal("stop did not reach awaiting gap")
	}
	deadline := time.Now().Add(time.Second)
	for actor.status().Busy && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if snapshot := actor.status(); snapshot.Busy || snapshot.Phase != phaseIdle {
		t.Fatalf("after stop = %+v", snapshot)
	}
	if b.gapActor("gap_stop") != nil {
		t.Fatal("gap route survived stop")
	}
}
