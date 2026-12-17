package feishu

import (
	"context"
	"encoding/json"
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
	if err := c.PutCardContent(ctx, cardID, "hi", 2); err != nil {
		t.Fatalf("PutCardContent: %v", err)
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
