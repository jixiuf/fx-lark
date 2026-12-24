package state

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestStoreRoutesPersistBesideConversations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set("p2p:ou_1", Conversation{SessionID: "session-1"}); err != nil {
		t.Fatal(err)
	}
	if err := store.BindRoute("oc_p2p", "message", "om_reply", "p2p:ou_1"); err != nil {
		t.Fatal(err)
	}
	if err := store.BindRoute("oc_p2p", "thread", "omt_1", "p2p:ou_1:thread:om_root"); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var disk struct {
		Conversations map[string]Conversation            `json:"conversations"`
		Routes        map[string]map[string]RouteBinding `json:"routes"`
	}
	if err := json.Unmarshal(raw, &disk); err != nil {
		t.Fatal(err)
	}
	if got := disk.Conversations["p2p:ou_1"].SessionID; got != "session-1" {
		t.Fatalf("session id = %q, want session-1", got)
	}
	if got := disk.Routes["oc_p2p"]["message:om_reply"].ConversationID; got != "p2p:ou_1" {
		t.Fatalf("message route = %q, want p2p:ou_1", got)
	}
	if got := disk.Routes["oc_p2p"]["thread:omt_1"].ConversationID; got != "p2p:ou_1:thread:om_root" {
		t.Fatalf("thread route = %q, want topic conversation", got)
	}

	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := reopened.ResolveRoute("oc_p2p", "message", "om_reply"); !ok || got != "p2p:ou_1" {
		t.Fatalf("reopened message route = %q, %v", got, ok)
	}
	if got, ok := reopened.ResolveRoute("oc_p2p", "thread", "omt_1"); !ok || got != "p2p:ou_1:thread:om_root" {
		t.Fatalf("reopened thread route = %q, %v", got, ok)
	}
}

func TestStoreOpensLegacyStateWithoutRoutes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	legacy := `{
  "conversations": {
    "group:oc_1": {
      "sessionId": "legacy-session",
      "workspace": "/tmp/work"
    }
  }
}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := store.Get("group:oc_1"); got.SessionID != "legacy-session" || got.Workspace != "/tmp/work" {
		t.Fatalf("legacy conversation = %#v", got)
	}
	if _, ok := store.ResolveRoute("oc_1", "message", "om_unknown"); ok {
		t.Fatal("legacy store unexpectedly contained a route")
	}
	if err := store.BindRoute("oc_1", "message", "om_new", "group:oc_1"); err != nil {
		t.Fatal(err)
	}
	if got := store.Get("group:oc_1").SessionID; got != "legacy-session" {
		t.Fatalf("route write changed legacy conversation: %q", got)
	}
}

func TestStoreRoutesAreIsolatedByChat(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.BindRoute("oc_a", "message", "om_same", "group:oc_a:thread:om_a"); err != nil {
		t.Fatal(err)
	}
	if err := store.BindRoute("oc_b", "message", "om_same", "group:oc_b:thread:om_b"); err != nil {
		t.Fatal(err)
	}
	if got, ok := store.ResolveRoute("oc_a", "message", "om_same"); !ok || got != "group:oc_a:thread:om_a" {
		t.Fatalf("chat A route = %q, %v", got, ok)
	}
	if got, ok := store.ResolveRoute("oc_b", "message", "om_same"); !ok || got != "group:oc_b:thread:om_b" {
		t.Fatalf("chat B route = %q, %v", got, ok)
	}
}

func TestStoreBindRouteValidatesInputs(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		chatID, kind, id, conversationID string
	}{
		{kind: "message", id: "om_1", conversationID: "p2p:ou_1"},
		{chatID: "oc_1", id: "om_1", conversationID: "p2p:ou_1"},
		{chatID: "oc_1", kind: "message", conversationID: "p2p:ou_1"},
		{chatID: "oc_1", kind: "message", id: "om_1"},
	} {
		if err := store.BindRoute(tc.chatID, tc.kind, tc.id, tc.conversationID); err == nil {
			t.Fatalf("BindRoute(%q, %q, %q, %q) succeeded", tc.chatID, tc.kind, tc.id, tc.conversationID)
		}
	}
}
