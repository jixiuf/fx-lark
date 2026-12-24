package routing

import "testing"

type memoryRouteStore struct {
	routes map[string]string
}

func newMemoryRouteStore() *memoryRouteStore {
	return &memoryRouteStore{routes: map[string]string{}}
}

func routeStoreKey(chatID, kind, id string) string {
	return chatID + "\x00" + kind + "\x00" + id
}

func (s *memoryRouteStore) ResolveRoute(chatID, kind, id string) (string, bool) {
	value, ok := s.routes[routeStoreKey(chatID, kind, id)]
	return value, ok
}

func (s *memoryRouteStore) BindRoute(chatID, kind, id, conversationID string) error {
	s.routes[routeStoreKey(chatID, kind, id)] = conversationID
	return nil
}

func (s *memoryRouteStore) get(chatID, kind, id string) string {
	return s.routes[routeStoreKey(chatID, kind, id)]
}

func TestResolveP2PQuoteUsesSharedWithoutKnownBinding(t *testing.T) {
	store := newMemoryRouteStore()
	router := New(store)
	surface := Surface{
		MessageID:    "om_quote",
		ChatID:       "oc_p2p",
		ChatType:     ChatTypeP2P,
		SenderOpenID: "ou_1",
		RootID:       "om_bot_reply",
		ParentID:     "om_bot_reply",
	}

	decision, err := router.Resolve(surface, SessionModeTopic, "ou_bot")
	if err != nil {
		t.Fatal(err)
	}
	if got := decision.ConversationID.String(); got != "p2p:ou_1" {
		t.Fatalf("conversation = %q, want shared", got)
	}
	if decision.BindingMatched || decision.CreateTopic {
		t.Fatalf("decision = %#v, want unbound shared route", decision)
	}
	if len(store.routes) != 0 {
		t.Fatalf("Resolve wrote routes: %#v", store.routes)
	}
}

func TestResolveP2PQuoteUsesKnownMessageBinding(t *testing.T) {
	store := newMemoryRouteStore()
	store.routes[routeStoreKey("oc_p2p", "message", "om_bot_reply")] = "p2p:ou_1:thread:om_topic"
	router := New(store)
	surface := Surface{
		MessageID:    "om_quote",
		ChatID:       "oc_p2p",
		ChatType:     ChatTypeP2P,
		SenderOpenID: "ou_1",
		RootID:       "om_bot_reply",
		ParentID:     "om_bot_reply",
	}

	decision, err := router.Resolve(surface, SessionModeTopic, "ou_bot")
	if err != nil {
		t.Fatal(err)
	}
	if got := decision.ConversationID.String(); got != "p2p:ou_1:thread:om_topic" {
		t.Fatalf("conversation = %q", got)
	}
	if !decision.BindingMatched {
		t.Fatal("known message binding was not reported")
	}
	if got := store.get("oc_p2p", "message", "om_quote"); got != "" {
		t.Fatalf("Resolve wrote quote binding %q", got)
	}
	if err := router.Observe(decision, surface); err != nil {
		t.Fatal(err)
	}
	if got := store.get("oc_p2p", "message", "om_quote"); got != decision.ConversationID.String() {
		t.Fatalf("observed quote binding = %q", got)
	}
}

func TestResolveKnownThreadBinding(t *testing.T) {
	store := newMemoryRouteStore()
	store.routes[routeStoreKey("oc_1", "thread", "omt_1")] = "group:oc_1:thread:om_root"
	router := New(store)

	surface := Surface{
		MessageID: "om_reply",
		ChatID:    "oc_1",
		ChatType:  "group",
		ThreadID:  "omt_1",
		RootID:    "om_root",
	}
	decision, err := router.Resolve(surface, SessionModeTopic, "ou_bot")
	if err != nil {
		t.Fatal(err)
	}
	if got := decision.ConversationID.String(); got != "group:oc_1:thread:om_root" {
		t.Fatalf("conversation = %q", got)
	}
	if !decision.BindingMatched {
		t.Fatal("known thread binding was not reported")
	}
	if got := store.get("oc_1", "message", "om_reply"); got != "" {
		t.Fatalf("Resolve wrote reply binding %q", got)
	}
	if err := router.Observe(decision, surface); err != nil {
		t.Fatal(err)
	}
	if got := store.get("oc_1", "message", "om_reply"); got != decision.ConversationID.String() {
		t.Fatalf("observed reply binding = %q", got)
	}
}

func TestResolveUnknownRealThreadCreatesCompatibleTopicID(t *testing.T) {
	router := New(newMemoryRouteStore())
	decision, err := router.Resolve(Surface{
		MessageID:    "om_reply",
		ChatID:       "oc_p2p",
		ChatType:     ChatTypeP2P,
		SenderOpenID: "ou_1",
		ThreadID:     "omt_1",
		RootID:       "om_root",
	}, SessionModeTopic, "ou_bot")
	if err != nil {
		t.Fatal(err)
	}
	if got := decision.ConversationID.String(); got != "p2p:ou_1:thread:om_root" {
		t.Fatalf("conversation = %q", got)
	}
	if decision.CreateTopic || decision.BindingMatched {
		t.Fatalf("decision = %#v", decision)
	}
}

func TestResolveTopLevelMentionCreatesTopic(t *testing.T) {
	for _, tc := range []struct {
		name    string
		surface Surface
		want    string
	}{
		{
			name: "p2p",
			surface: Surface{MessageID: "om_p2p", ChatID: "oc_p2p", ChatType: ChatTypeP2P,
				SenderOpenID: "ou_1", Mentions: []Mention{{OpenID: "ou_bot"}}},
			want: "p2p:ou_1:thread:om_p2p",
		},
		{
			name: "group",
			surface: Surface{MessageID: "om_group", ChatID: "oc_1", ChatType: "group",
				SenderOpenID: "ou_1", Mentions: []Mention{{OpenID: "ou_bot"}}},
			want: "group:oc_1:thread:om_group",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newMemoryRouteStore()
			decision, err := New(store).Resolve(tc.surface, SessionModeTopic, "ou_bot")
			if err != nil {
				t.Fatal(err)
			}
			if got := decision.ConversationID.String(); got != tc.want {
				t.Fatalf("conversation = %q, want %q", got, tc.want)
			}
			if !decision.CreateTopic {
				t.Fatal("top-level mention did not request topic creation")
			}
			if got := store.get(tc.surface.ChatID, "message", tc.surface.MessageID); got != "" {
				t.Fatalf("Resolve wrote root binding %q", got)
			}
			if err := New(store).Observe(decision, tc.surface); err != nil {
				t.Fatal(err)
			}
			if got := store.get(tc.surface.ChatID, "message", tc.surface.MessageID); got != tc.want {
				t.Fatalf("observed root binding = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestResolveSharedModeOverridesKnownTopicBinding(t *testing.T) {
	store := newMemoryRouteStore()
	store.routes[routeStoreKey("oc_1", "thread", "omt_1")] = "group:oc_1:thread:om_root"
	router := New(store)

	surface := Surface{
		MessageID: "om_reply",
		ChatID:    "oc_1",
		ChatType:  "group",
		ThreadID:  "omt_1",
		RootID:    "om_root",
	}
	decision, err := router.Resolve(surface, SessionModeShared, "ou_bot")
	if err != nil {
		t.Fatal(err)
	}
	if got := decision.ConversationID.String(); got != "group:oc_1" {
		t.Fatalf("conversation = %q, want shared override", got)
	}
	if decision.BindingMatched || decision.CreateTopic {
		t.Fatalf("decision = %#v", decision)
	}
	if got := store.routes[routeStoreKey("oc_1", "thread", "omt_1")]; got != "group:oc_1:thread:om_root" {
		t.Fatalf("shared resolution rewrote topic binding to %q", got)
	}
	if got := store.get("oc_1", "message", "om_reply"); got != "" {
		t.Fatalf("Resolve wrote current message binding %q", got)
	}
	if err := router.Observe(decision, surface); err != nil {
		t.Fatal(err)
	}
	if got := store.get("oc_1", "message", "om_reply"); got != "group:oc_1" {
		t.Fatalf("observed current message binding = %q", got)
	}
}

func TestBindOutboundReplyMakesLaterQuoteRoutable(t *testing.T) {
	store := newMemoryRouteStore()
	router := New(store)
	id := ConversationID("p2p:ou_1:thread:om_topic")
	if err := router.Bind(id, Surface{ChatID: "oc_p2p", MessageID: "om_bot_reply"}); err != nil {
		t.Fatal(err)
	}

	decision, err := router.Resolve(Surface{
		MessageID:    "om_quote",
		ChatID:       "oc_p2p",
		ChatType:     ChatTypeP2P,
		SenderOpenID: "ou_1",
		RootID:       "om_bot_reply",
		ParentID:     "om_bot_reply",
	}, SessionModeTopic, "ou_bot")
	if err != nil {
		t.Fatal(err)
	}
	if decision.ConversationID != id || !decision.BindingMatched {
		t.Fatalf("decision = %#v, want bound %q", decision, id)
	}
}

func TestResolveDoesNotCrossChatRouteBindings(t *testing.T) {
	store := newMemoryRouteStore()
	store.routes[routeStoreKey("oc_a", "message", "om_same")] = "group:oc_a:thread:om_a"
	store.routes[routeStoreKey("oc_b", "message", "om_same")] = "group:oc_b:thread:om_b"
	router := New(store)

	for _, tc := range []struct {
		chatID string
		want   ConversationID
	}{
		{chatID: "oc_a", want: "group:oc_a:thread:om_a"},
		{chatID: "oc_b", want: "group:oc_b:thread:om_b"},
	} {
		decision, err := router.Resolve(Surface{
			MessageID: "om_current",
			ChatID:    tc.chatID,
			ChatType:  "group",
			RootID:    "om_same",
		}, SessionModeTopic, "ou_bot")
		if err != nil {
			t.Fatal(err)
		}
		if decision.ConversationID != tc.want || !decision.BindingMatched {
			t.Fatalf("chat %s decision = %#v, want %q", tc.chatID, decision, tc.want)
		}
	}
}

func TestSharedObserveDoesNotOverwriteTopicMessage(t *testing.T) {
	store := newMemoryRouteStore()
	key := routeStoreKey("oc_1", RouteKindMessage, "om_root")
	store.routes[key] = "group:oc_1:thread:om_root"
	router := New(store)
	decision := Decision{ConversationID: "group:oc_1"}
	if err := router.Observe(decision, Surface{ChatID: "oc_1", ChatType: "group", MessageID: "om_root"}); err != nil {
		t.Fatal(err)
	}
	if got := store.routes[key]; got != "group:oc_1:thread:om_root" {
		t.Fatalf("shared observe overwrote topic route with %q", got)
	}
}

func TestBindDoesNotOverwriteConflictingRoute(t *testing.T) {
	store := newMemoryRouteStore()
	store.routes[routeStoreKey("oc_1", RouteKindThread, "omt_a")] = "group:oc_1:thread:om_a"
	store.routes[routeStoreKey("oc_1", RouteKindMessage, "om_b")] = "group:oc_1:thread:om_b"
	router := New(store)

	decision, err := router.Resolve(Surface{
		MessageID: "om_current", ChatID: "oc_1", ChatType: "group",
		ThreadID: "omt_a", ParentID: "om_b",
	}, SessionModeTopic, "ou_bot")
	if err != nil {
		t.Fatal(err)
	}
	if decision.ConversationID != ConversationID("group:oc_1:thread:om_a") {
		t.Fatalf("thread route lost to quoted parent: %+v", decision)
	}
	if err := router.Observe(decision, Surface{
		MessageID: "om_current", ChatID: "oc_1", ChatType: "group",
		ThreadID: "omt_a", ParentID: "om_b",
	}); err != nil {
		t.Fatal(err)
	}
	if got := store.routes[routeStoreKey("oc_1", RouteKindMessage, "om_b")]; got != "group:oc_1:thread:om_b" {
		t.Fatalf("conflicting historical route overwritten with %q", got)
	}
	if got := store.routes[routeStoreKey("oc_1", RouteKindMessage, "om_current")]; got != decision.ConversationID.String() {
		t.Fatalf("current message route = %q, want %q", got, decision.ConversationID)
	}
}

func TestResolveRejectsInvalidSessionMode(t *testing.T) {
	_, err := New(newMemoryRouteStore()).Resolve(Surface{}, "invalid", "")
	if err == nil {
		t.Fatal("invalid mode succeeded")
	}
}
