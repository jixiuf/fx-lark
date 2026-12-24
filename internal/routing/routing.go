package routing

import "fmt"

const (
	SessionModeTopic  = "topic"
	SessionModeShared = "shared"

	ChatTypeP2P = "p2p"

	RouteKindMessage = "message"
	RouteKindThread  = "thread"
)

// ConversationID is the stable identifier of one fx conversation. Its string
// representation intentionally matches the historical conversation keys.
type ConversationID string

func (id ConversationID) String() string { return string(id) }

// Mention contains the identifiers needed to decide whether a message
// mentions the current bot without depending on the Feishu package.
type Mention struct {
	OpenID        string
	UnionID       string
	UserID        string
	MentionedType string
}

// Surface describes the Feishu surface on which an inbound or outbound
// message appears. Route bindings connect message and thread identifiers to a
// stable ConversationID even when Feishu later presents the same conversation
// through a different surface.
type Surface struct {
	MessageID    string
	ChatID       string
	ChatType     string
	ThreadID     string
	RootID       string
	ParentID     string
	SenderOpenID string
	Mentions     []Mention
}

// Decision is the result of resolving one inbound surface.
type Decision struct {
	ConversationID ConversationID
	// CreateTopic is true only when a top-level mention in topic mode creates a
	// new topic conversation. Existing bindings and existing threads leave it
	// false.
	CreateTopic bool
	// BindingMatched reports that an existing message or thread route selected
	// the conversation.
	BindingMatched bool
}

// RouteStore is the persistence boundary used by Router. The string boundary
// keeps state storage independent from routing's domain types.
type RouteStore interface {
	ResolveRoute(chatID, kind, id string) (conversationID string, ok bool)
	BindRoute(chatID, kind, id, conversationID string) error
}

// Router maps Feishu message surfaces to stable conversation identifiers.
type Router struct {
	store RouteStore
}

func New(store RouteStore) *Router { return &Router{store: store} }

// Resolve selects a conversation for surface without mutating route state.
// Shared mode has absolute precedence over existing topic bindings. In topic
// mode, known thread/root/parent/message bindings are reused; an unknown real
// thread gets a topic conversation; an ordinary P2P quote with no known binding
// stays in the shared conversation; and a top-level bot mention creates a topic
// conversation. Call Observe only after the message passes admission checks.
func (r *Router) Resolve(surface Surface, sessionMode, botOpenID string) (Decision, error) {
	if sessionMode != SessionModeTopic && sessionMode != SessionModeShared {
		return Decision{}, fmt.Errorf("invalid session mode %q", sessionMode)
	}

	shared := sharedConversationID(surface)
	if sessionMode == SessionModeShared {
		return Decision{ConversationID: shared}, nil
	}

	if surface.ThreadID != "" {
		if id, ok := r.resolveRealThread(surface); ok {
			return Decision{ConversationID: id, BindingMatched: true}, nil
		}
		anchor := firstNonEmpty(surface.RootID, surface.MessageID, surface.ThreadID)
		return Decision{ConversationID: topicConversationID(surface, anchor)}, nil
	}

	if id, ok := r.resolveKnownQuote(surface); ok {
		return Decision{ConversationID: id, BindingMatched: true}, nil
	}

	// Group reply chains are topic surfaces even when this process has not seen
	// their root before. P2P quotes are different: Feishu supplies root/parent
	// for ordinary quotes too, so only a known binding may move them away from
	// the shared conversation.
	if surface.ChatType != ChatTypeP2P {
		if anchor := firstNonEmpty(surface.RootID, surface.ParentID); anchor != "" {
			return Decision{ConversationID: topicConversationID(surface, anchor)}, nil
		}
	}

	if isBotMentioned(surface.Mentions, botOpenID) && surface.MessageID != "" && surface.RootID == "" && surface.ParentID == "" {
		return Decision{
			ConversationID: topicConversationID(surface, surface.MessageID),
			CreateTopic:    true,
		}, nil
	}

	return Decision{ConversationID: shared}, nil
}

// Observe persists the identifiers learned from an admitted message. In shared
// mode it binds only the current message: existing topic/root bindings must
// survive a temporary shared-mode override.
func (r *Router) Observe(decision Decision, surface Surface) error {
	if decision.ConversationID == "" {
		return fmt.Errorf("empty conversation id")
	}
	if decision.ConversationID == sharedConversationID(surface) {
		return r.bindCurrentMessage(surface.ChatID, surface.MessageID, decision.ConversationID)
	}
	return r.Bind(decision.ConversationID, surface)
}

// Bind associates all identifiers present on surface with id. It is also used
// after sending a reply, so quoting the reply can recover the same conversation.
func (r *Router) Bind(id ConversationID, surface Surface) error {
	if id == "" {
		return fmt.Errorf("empty conversation id")
	}
	if surface.ChatID == "" {
		return fmt.Errorf("empty route chat id")
	}
	if r == nil || r.store == nil {
		return nil
	}
	for _, ref := range routeRefs(surface) {
		if existing, ok := r.store.ResolveRoute(surface.ChatID, ref.kind, ref.id); ok {
			if existing != id.String() {
				// Route history is immutable. A message can quote another
				// conversation without transferring that quoted surface's ownership.
				continue
			}
			continue
		}
		if err := r.store.BindRoute(surface.ChatID, ref.kind, ref.id, id.String()); err != nil {
			return err
		}
	}
	return nil
}

type routeRef struct {
	kind string
	id   string
}

func routeRefs(surface Surface) []routeRef {
	refs := make([]routeRef, 0, 4)
	seen := map[routeRef]bool{}
	add := func(kind, id string) {
		ref := routeRef{kind: kind, id: id}
		if id == "" || seen[ref] {
			return
		}
		seen[ref] = true
		refs = append(refs, ref)
	}
	add(RouteKindThread, surface.ThreadID)
	add(RouteKindMessage, surface.RootID)
	add(RouteKindMessage, surface.ParentID)
	add(RouteKindMessage, surface.MessageID)
	return refs
}

func (r *Router) resolveRealThread(surface Surface) (ConversationID, bool) {
	if r == nil || r.store == nil {
		return "", false
	}
	refs := []routeRef{{kind: RouteKindThread, id: surface.ThreadID}, {kind: RouteKindMessage, id: surface.RootID}}
	for _, ref := range refs {
		if ref.id == "" {
			continue
		}
		if value, ok := r.store.ResolveRoute(surface.ChatID, ref.kind, ref.id); ok && value != "" {
			return ConversationID(value), true
		}
	}
	return "", false
}

func (r *Router) resolveKnownQuote(surface Surface) (ConversationID, bool) {
	if r == nil || r.store == nil {
		return "", false
	}
	refs := []routeRef{{kind: RouteKindMessage, id: surface.RootID}, {kind: RouteKindMessage, id: surface.ParentID}, {kind: RouteKindMessage, id: surface.MessageID}}
	for _, ref := range refs {
		if ref.id == "" {
			continue
		}
		if value, ok := r.store.ResolveRoute(surface.ChatID, ref.kind, ref.id); ok && value != "" {
			return ConversationID(value), true
		}
	}
	return "", false
}

func (r *Router) bindCurrentMessage(chatID, messageID string, id ConversationID) error {
	if r == nil || r.store == nil || messageID == "" {
		return nil
	}
	if existing, ok := r.store.ResolveRoute(chatID, RouteKindMessage, messageID); ok {
		// Shared-mode observation must not steal a historical topic surface.
		if existing != id.String() {
			return nil
		}
		return nil
	}
	return r.store.BindRoute(chatID, RouteKindMessage, messageID, id.String())
}

func sharedConversationID(surface Surface) ConversationID {
	if surface.ChatType == ChatTypeP2P {
		return ConversationID("p2p:" + surface.SenderOpenID)
	}
	return ConversationID("group:" + surface.ChatID)
}

func topicConversationID(surface Surface, anchor string) ConversationID {
	return ConversationID(sharedConversationID(surface).String() + ":thread:" + anchor)
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func isBotMentioned(mentions []Mention, botOpenID string) bool {
	if len(mentions) == 0 {
		return false
	}
	if botOpenID == "" {
		for _, mention := range mentions {
			if mention.MentionedType == "bot" || mention.MentionedType == "" {
				return true
			}
		}
		return false
	}
	for _, mention := range mentions {
		if mention.OpenID == botOpenID || mention.UnionID == botOpenID || mention.UserID == botOpenID {
			return true
		}
	}
	return false
}
