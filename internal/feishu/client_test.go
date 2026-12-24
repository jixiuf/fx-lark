package feishu

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClientCardAndReplyFlow(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			io_WriteJSON(w, map[string]any{"code": 0, "msg": "ok", "tenant_access_token": "tok", "expire": 7200})
		case "/open-apis/bot/v3/info":
			io_WriteJSON(w, map[string]any{"code": 0, "msg": "ok", "bot": map[string]any{"open_id": "ou_bot"}})
		case "/open-apis/cardkit/v1/cards":
			io_WriteJSON(w, map[string]any{"code": 0, "msg": "ok", "data": map[string]any{"card_id": "card_1"}})
		case "/open-apis/im/v1/messages/om_in/reply":
			io_WriteJSON(w, map[string]any{"code": 0, "msg": "ok", "data": map[string]any{"message_id": "om_out"}})
		case "/open-apis/im/v1/messages/om_in/reactions":
			io_WriteJSON(w, map[string]any{"code": 0, "msg": "ok", "data": map[string]any{"reaction_id": "r_1"}})
		case "/open-apis/im/v1/messages/om_parent":
			io_WriteJSON(w, map[string]any{"code": 0, "msg": "ok", "data": map[string]any{
				"items": []any{map[string]any{
					"message_id": "om_parent",
					"msg_type":   "text",
					"body":       map[string]any{"content": `{"text":"被引用的原文"}`},
				}},
			}})
		case "/open-apis/im/v1/messages/om_merge":
			io_WriteJSON(w, map[string]any{"code": 0, "msg": "ok", "data": map[string]any{
				"items": []any{
					map[string]any{"message_id": "om_merge", "msg_type": "merge_forward", "body": map[string]any{"content": `{"content":"[Merged and Forwarded Message]"}`}},
					map[string]any{"message_id": "om_sub1", "upper_message_id": "om_merge", "msg_type": "text", "body": map[string]any{"content": `{"text":"第一条"}`}},
					map[string]any{"message_id": "om_sub2", "upper_message_id": "om_merge", "msg_type": "image", "body": map[string]any{"content": `{"image_key":"img_sub"}`}},
				},
			}})
		case "/open-apis/im/v1/messages/om_img/resources/img_key":
			if r.URL.Query().Get("type") != "image" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("PNGDATA"))
		default:
			io_WriteJSON(w, map[string]any{"code": 0, "msg": "ok", "data": map[string]any{}})
		}
	}))
	defer srv.Close()

	c := NewClient("app", "secret", srv.URL)
	ctx := context.Background()

	botID, err := c.BotOpenID(ctx)
	if err != nil || botID != "ou_bot" {
		t.Fatalf("BotOpenID = %q, %v", botID, err)
	}
	cardID, err := c.CreateCard(ctx, map[string]any{"schema": "2.0"})
	if err != nil || cardID != "card_1" {
		t.Fatalf("CreateCard = %q, %v", cardID, err)
	}
	msgID, err := c.ReplyCard(ctx, "om_in", cardID)
	if err != nil || msgID != "om_out" {
		t.Fatalf("ReplyCard = %q, %v", msgID, err)
	}
	if err := c.AddReaction(ctx, "om_in", "Get"); err != nil {
		t.Fatalf("AddReaction: %v", err)
	}
	fetched, err := c.GetMessage(ctx, "om_parent")
	if err != nil || fetched.MsgType != "text" || fetched.Content != `{"text":"被引用的原文"}` {
		t.Fatalf("GetMessage = %+v, %v", fetched, err)
	}
	imgData, mimeType, err := c.GetMessageResource(ctx, "om_img", "img_key", "image")
	if err != nil || string(imgData) != "PNGDATA" || mimeType != "image/png" {
		t.Fatalf("GetMessageResource = %q, %q, %v", imgData, mimeType, err)
	}
	merged, err := c.GetMessage(ctx, "om_merge")
	if err != nil || merged.MsgType != "merge_forward" || len(merged.Children) != 2 {
		t.Fatalf("GetMessage merge = %+v, %v", merged, err)
	}
	if merged.Children[0].MsgType != "text" || merged.Children[1].MsgType != "image" {
		t.Fatalf("merge children = %+v", merged.Children)
	}
	if err := c.PutElementContent(ctx, cardID, "content", "hi", 2); err != nil {
		t.Fatalf("PutElementContent: %v", err)
	}
	if err := c.CloseCardStreaming(ctx, cardID, "hi", 3); err != nil {
		t.Fatalf("CloseCardStreaming: %v", err)
	}
	if err := c.UpdateCard(ctx, cardID, map[string]any{"schema": "2.0"}, 4); err != nil {
		t.Fatalf("UpdateCard: %v", err)
	}
	if len(paths) == 0 {
		t.Fatal("no requests recorded")
	}
	t.Logf("paths: %s", strings.Join(paths, ", "))
}

func io_WriteJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func TestSendMessage(t *testing.T) {
	var gotQuery string
	var gotBody map[string]any
	var badTypeCalled bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
			io_WriteJSON(w, map[string]any{"code": 0, "msg": "ok", "tenant_access_token": "tok", "expire": 7200})
		case strings.HasSuffix(r.URL.Path, "/im/v1/messages") && r.Method == http.MethodPost:
			gotQuery = r.URL.Query().Get("receive_id_type")
			gotBody = map[string]any{}
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
			io_WriteJSON(w, map[string]any{"code": 0, "msg": "ok", "data": map[string]any{"message_id": "om_sent"}})
		default:
			badTypeCalled = true
			io_WriteJSON(w, map[string]any{"code": 0, "msg": "ok", "data": map[string]any{}})
		}
	}))
	defer srv.Close()
	c := NewClient("app", "secret", srv.URL)
	id, err := c.Send(context.Background(), "chat_id", "oc_group", "text", `{"text":"hi"}`)
	if err != nil {
		t.Fatal(err)
	}
	if id != "om_sent" {
		t.Fatalf("id = %q", id)
	}
	if gotQuery != "chat_id" {
		t.Fatalf("receive_id_type = %q", gotQuery)
	}
	if gotBody["receive_id"] != "oc_group" || gotBody["msg_type"] != "text" || gotBody["content"] != `{"text":"hi"}` {
		t.Fatalf("body = %v", gotBody)
	}
	if _, err := c.Send(context.Background(), "email", "x", "text", "{}"); err == nil || badTypeCalled {
		t.Fatalf("unsupported receive_id_type should fail locally: err=%v called=%v", err, badTypeCalled)
	}
}

func TestReplyRequiresMessageID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			io_WriteJSON(w, map[string]any{"code": 0, "msg": "ok", "tenant_access_token": "tok", "expire": 7200})
		case "/open-apis/im/v1/messages/om_in/reply":
			io_WriteJSON(w, map[string]any{"code": 0, "msg": "ok", "data": map[string]any{}})
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	c := NewClient("app", "secret", srv.URL)
	if _, err := c.Reply(context.Background(), "om_in", "text", `{"text":"hi"}`); err == nil || !strings.Contains(err.Error(), "missing message_id") {
		t.Fatalf("Reply error = %v, want missing message_id", err)
	}
}

func TestReplyInThreadSendsFlag(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			io_WriteJSON(w, map[string]any{"code": 0, "msg": "ok", "tenant_access_token": "tok", "expire": 7200})
		case "/open-apis/im/v1/messages/om_in/reply":
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &body)
			io_WriteJSON(w, map[string]any{"code": 0, "msg": "ok", "data": map[string]any{"message_id": "om_out"}})
		default:
			io_WriteJSON(w, map[string]any{"code": 0, "msg": "ok", "data": map[string]any{}})
		}
	}))
	defer srv.Close()

	c := NewClient("app", "secret", srv.URL)
	if _, err := c.ReplyInThread(context.Background(), "om_in", "text", `{"text":"hi"}`); err != nil {
		t.Fatal(err)
	}
	if body["reply_in_thread"] != true {
		t.Fatalf("reply_in_thread flag missing: %v", body)
	}

	body = nil
	if _, err := c.Reply(context.Background(), "om_in", "text", `{"text":"hi"}`); err != nil {
		t.Fatal(err)
	}
	if _, ok := body["reply_in_thread"]; ok {
		t.Fatalf("plain reply should not send the flag: %v", body)
	}
}
