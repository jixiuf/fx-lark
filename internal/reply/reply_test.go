package reply

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fx-lark/internal/card"
	"fx-lark/internal/feishu"
)

type surfaceServer struct {
	t          *testing.T
	createCard bool
	cardCode   int
	reply      func(map[string]any) (int, string)
}

func (s *surfaceServer) handler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/open-apis/auth/v3/tenant_access_token/internal":
		writeSurfaceJSON(w, map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
	case "/open-apis/cardkit/v1/cards":
		if !s.createCard {
			s.t.Fatalf("unexpected card creation")
		}
		if s.cardCode != 0 {
			writeSurfaceJSON(w, map[string]any{"code": s.cardCode, "msg": "test"})
			return
		}
		writeSurfaceJSON(w, map[string]any{"code": 0, "data": map[string]any{"card_id": "card_1"}})
	case "/open-apis/im/v1/messages/om_in/reply":
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			s.t.Fatalf("decode reply body: %v", err)
		}
		code, messageID := s.reply(body)
		writeSurfaceJSON(w, map[string]any{"code": code, "msg": "test", "data": map[string]any{"message_id": messageID}})
	default:
		s.t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
	}
}

func writeSurfaceJSON(w http.ResponseWriter, value any) {
	_ = json.NewEncoder(w).Encode(value)
}

func newSurfaceReply(t *testing.T, server *surfaceServer, streaming, inThread bool) (*Reply, func()) {
	t.Helper()
	httpServer := httptest.NewServer(http.HandlerFunc(server.handler))
	rep := New(feishu.NewClient("app", "secret", httpServer.URL), "om_in", "key", "run", streaming, inThread, t.Logf)
	return rep, func() {
		if rep.tickCancel != nil {
			rep.tickCancel()
		}
		if rep.tickDone != nil {
			select {
			case <-rep.tickDone:
			case <-time.After(time.Second):
				t.Error("reply ticker did not stop")
			}
		}
		httpServer.Close()
	}
}

func TestStartPublishesThreadSurface(t *testing.T) {
	server := &surfaceServer{t: t, createCard: true}
	server.reply = func(body map[string]any) (int, string) {
		if body["reply_in_thread"] != true {
			t.Fatalf("reply_in_thread = %v", body["reply_in_thread"])
		}
		return 0, "om_thread"
	}
	rep, cleanup := newSurfaceReply(t, server, true, true)
	defer cleanup()

	callback := make(chan Surface, 1)
	rep.OnSurface(func(surface Surface) {
		if got, ok := rep.Surface(); !ok || got != surface {
			t.Errorf("Surface during callback = %+v, %v", got, ok)
		}
		callback <- surface
	})
	rep.Start(context.Background())

	want := Surface{MessageID: "om_thread", InThread: true}
	if got, ok := rep.Surface(); !ok || got != want {
		t.Fatalf("Surface = %+v, %v; want %+v, true", got, ok, want)
	}
	select {
	case got := <-callback:
		if got != want {
			t.Fatalf("callback = %+v, want %+v", got, want)
		}
	case <-time.After(time.Second):
		t.Fatal("surface callback not called")
	}

	late := make(chan Surface, 1)
	rep.OnSurface(func(surface Surface) { late <- surface })
	select {
	case got := <-late:
		if got != want {
			t.Fatalf("late callback = %+v, want %+v", got, want)
		}
	case <-time.After(time.Second):
		t.Fatal("late surface callback not called")
	}
}

func TestSurfaceConcurrentRegistration(t *testing.T) {
	server := &surfaceServer{t: t, createCard: true}
	server.reply = func(map[string]any) (int, string) { return 0, "om_concurrent" }
	rep, cleanup := newSurfaceReply(t, server, true, false)
	defer cleanup()

	const callbacks = 100
	var ready sync.WaitGroup
	var done sync.WaitGroup
	ready.Add(callbacks)
	done.Add(callbacks)
	var callbackCount atomic.Int32
	for range callbacks {
		go func() {
			defer done.Done()
			ready.Done()
			rep.OnSurface(func(surface Surface) {
				if surface != (Surface{MessageID: "om_concurrent"}) {
					t.Errorf("callback surface = %+v", surface)
				}
				callbackCount.Add(1)
			})
		}()
	}
	ready.Wait()
	rep.Start(context.Background())
	done.Wait()
	if got := callbackCount.Load(); got != callbacks {
		t.Fatalf("callback count = %d, want %d", got, callbacks)
	}
}

func TestStartPublishesPlainFallbackSurface(t *testing.T) {
	server := &surfaceServer{t: t, createCard: true}
	server.reply = func(body map[string]any) (int, string) {
		if body["reply_in_thread"] == true {
			return 230001, ""
		}
		return 0, "om_plain"
	}
	rep, cleanup := newSurfaceReply(t, server, true, true)
	defer cleanup()

	rep.Start(context.Background())
	want := Surface{MessageID: "om_plain", InThread: false}
	if got, ok := rep.Surface(); !ok || got != want {
		t.Fatalf("Surface = %+v, %v; want %+v, true", got, ok, want)
	}
}

func TestFinishAfterStartFailurePublishesSurface(t *testing.T) {
	server := &surfaceServer{t: t, createCard: true, cardCode: 230003}
	server.reply = func(body map[string]any) (int, string) {
		if body["reply_in_thread"] != true {
			t.Fatalf("reply_in_thread = %v", body["reply_in_thread"])
		}
		return 0, "om_final"
	}
	rep, cleanup := newSurfaceReply(t, server, true, true)
	defer cleanup()

	rep.Start(context.Background())
	if _, ok := rep.Surface(); ok {
		t.Fatal("failed Start published a surface")
	}
	rep.Finish(context.Background(), "answer", card.StatusDone, "")

	want := Surface{MessageID: "om_final", InThread: true}
	if got, ok := rep.Surface(); !ok || got != want {
		t.Fatalf("Surface = %+v, %v; want %+v, true", got, ok, want)
	}
}

func TestFinishPublishesPlainFallbackSurfaceOnce(t *testing.T) {
	server := &surfaceServer{t: t}
	server.reply = func(body map[string]any) (int, string) {
		if body["reply_in_thread"] == true {
			return 230001, ""
		}
		return 0, "om_plain"
	}
	rep, cleanup := newSurfaceReply(t, server, false, true)
	defer cleanup()

	var callbackCount atomic.Int32
	callback := make(chan Surface, 1)
	rep.OnSurface(func(surface Surface) {
		callbackCount.Add(1)
		callback <- surface
	})
	rep.Start(context.Background())
	if _, ok := rep.Surface(); ok {
		t.Fatal("non-streaming Start published a surface")
	}
	rep.Finish(context.Background(), "answer", card.StatusDone, "")

	want := Surface{MessageID: "om_plain", InThread: false}
	if got, ok := rep.Surface(); !ok || got != want {
		t.Fatalf("Surface = %+v, %v; want %+v, true", got, ok, want)
	}
	if got := <-callback; got != want {
		t.Fatalf("callback = %+v, want %+v", got, want)
	}
	if got := callbackCount.Load(); got != 1 {
		t.Fatalf("callback count = %d, want 1", got)
	}
}

func TestFinishTextFallbackPublishesActualSurfaceOnce(t *testing.T) {
	server := &surfaceServer{t: t}
	server.reply = func(body map[string]any) (int, string) {
		if body["msg_type"] == "interactive" {
			return 230002, ""
		}
		if body["reply_in_thread"] == true {
			return 230001, ""
		}
		return 0, "om_text"
	}
	rep, cleanup := newSurfaceReply(t, server, false, true)
	defer cleanup()

	var callbackCount atomic.Int32
	rep.OnSurface(func(Surface) { callbackCount.Add(1) })
	rep.Finish(context.Background(), "answer", card.StatusDone, "")

	want := Surface{MessageID: "om_text", InThread: false}
	if got, ok := rep.Surface(); !ok || got != want {
		t.Fatalf("Surface = %+v, %v; want %+v, true", got, ok, want)
	}
	if got := callbackCount.Load(); got != 1 {
		t.Fatalf("callback count = %d, want 1", got)
	}
}
