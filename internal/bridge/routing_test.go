package bridge

import (
	"testing"

	"fx-lark/internal/feishu"
	"fx-lark/internal/reply"
	"fx-lark/internal/routing"
)

func TestBridgeRouteP2PQuotePreservesSharedContext(t *testing.T) {
	b, _, _ := newTestBridge(t)
	msg := &feishu.Message{
		MessageID: "om_quote", ChatID: "oc_1", ChatType: "p2p",
		SenderOpenID: "ou_1", RootID: "om_old", ParentID: "om_bot_reply",
	}
	decision, err := b.resolveRoute(msg)
	if err != nil {
		t.Fatal(err)
	}
	if got := decision.ConversationID.String(); got != "p2p:ou_1" {
		t.Fatalf("ordinary P2P quote routed to %q, want shared conversation", got)
	}
}

func TestBridgeRouteBoundBotReplyRestoresConversation(t *testing.T) {
	b, _, _ := newTestBridge(t)
	want := routing.ConversationID("p2p:ou_1:thread:om_topic")
	if err := b.router.Bind(want, routing.Surface{ChatID: "oc_1", MessageID: "om_bot_reply"}); err != nil {
		t.Fatal(err)
	}
	msg := &feishu.Message{
		MessageID: "om_quote", ChatID: "oc_1", ChatType: "p2p",
		SenderOpenID: "ou_1", RootID: "om_topic", ParentID: "om_bot_reply",
	}
	decision, err := b.resolveRoute(msg)
	if err != nil {
		t.Fatal(err)
	}
	if decision.ConversationID != want || !decision.BindingMatched {
		t.Fatalf("bound reply decision = %+v, want %q", decision, want)
	}
}

func TestBridgeRoutePersistsAcrossRestart(t *testing.T) {
	b, _, _ := newTestBridge(t)
	want := routing.ConversationID("p2p:ou_1")
	b.bindReplySurface(want, &feishu.Message{ChatID: "oc_1", MessageID: "om_user"}, reply.Surface{MessageID: "om_bot"})

	restarted := routing.New(b.store)
	decision, err := restarted.Resolve(routing.Surface{
		MessageID: "om_followup", ChatID: "oc_1", ChatType: "p2p",
		SenderOpenID: "ou_1", ParentID: "om_bot",
	}, routing.SessionModeTopic, "ou_bot")
	if err != nil {
		t.Fatal(err)
	}
	if decision.ConversationID != want {
		t.Fatalf("restart decision = %q, want %q", decision.ConversationID, want)
	}
}
