package state

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Conversation is the persisted per-conversation binding.
type Conversation struct {
	SessionID         string `json:"sessionId,omitempty"`
	CapabilityPlanKey string `json:"capabilityPlanKey,omitempty"`
	Workspace         string `json:"workspace,omitempty"`
	TopicRootID       string `json:"topicRootId,omitempty"`
	// LastMsgID / LastMsgAt record the last message processed in the
	// conversation: the missed-context catch-up window for topic sessions
	// starts after it, and the shared-session gap prompt measures the idle
	// gap from LastMsgAt. They survive /new.
	LastMsgID string `json:"lastMsgID,omitempty"`
	LastMsgAt int64  `json:"lastMsgAt,omitempty"`
	App       string `json:"app,omitempty"`
	UpdatedAt int64  `json:"updatedAt,omitempty"`
}

// RouteBinding connects one external message surface to a conversation. Route
// data lives beside, rather than inside, conversations so deleting or replacing
// an fx session does not lose the surface history needed to route later quotes.
type RouteBinding struct {
	ConversationID string `json:"conversationId"`
	UpdatedAt      int64  `json:"updatedAt,omitempty"`
}

type fileState struct {
	Conversations map[string]Conversation            `json:"conversations"`
	Routes        map[string]map[string]RouteBinding `json:"routes,omitempty"`
}

// Store keeps conversation -> fx session bindings on disk.
type Store struct {
	path string
	mu   sync.Mutex
	data fileState
}

func Open(path string) (*Store, error) {
	s := &Store{
		path: path,
		data: fileState{
			Conversations: map[string]Conversation{},
			Routes:        map[string]map[string]RouteBinding{},
		},
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return s, nil
		}
		return nil, err
	}
	if len(raw) == 0 {
		return s, nil
	}
	if err := json.Unmarshal(raw, &s.data); err != nil {
		return nil, err
	}
	if s.data.Conversations == nil {
		s.data.Conversations = map[string]Conversation{}
	}
	if s.data.Routes == nil {
		s.data.Routes = map[string]map[string]RouteBinding{}
	}
	return s, nil
}

func (s *Store) Get(key string) Conversation {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data.Conversations[key]
}

// List returns a snapshot of every conversation binding.
func (s *Store) List() map[string]Conversation {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]Conversation, len(s.data.Conversations))
	for key, conv := range s.data.Conversations {
		out[key] = conv
	}
	return out
}

func (s *Store) Set(key string, conv Conversation) error {
	s.mu.Lock()
	conv.UpdatedAt = time.Now().UnixMilli()
	s.data.Conversations[key] = conv
	err := s.saveLocked()
	s.mu.Unlock()
	return err
}

func (s *Store) DeleteSession(key string) error {
	s.mu.Lock()
	conv, ok := s.data.Conversations[key]
	if ok {
		conv.SessionID = ""
		conv.TopicRootID = ""
		conv.UpdatedAt = time.Now().UnixMilli()
		s.data.Conversations[key] = conv
	}
	err := s.saveLocked()
	s.mu.Unlock()
	return err
}

// MarkTopicRoot records that the topic root message has been injected into
// the conversation's current fx session.
func (s *Store) MarkTopicRoot(key, rootID string) error {
	s.mu.Lock()
	conv := s.data.Conversations[key]
	conv.TopicRootID = rootID
	conv.UpdatedAt = time.Now().UnixMilli()
	s.data.Conversations[key] = conv
	err := s.saveLocked()
	s.mu.Unlock()
	return err
}

// MarkLastMessage records the last message processed in a conversation: the
// missed-context catch-up window starts after it, and the shared-session gap
// prompt measures the idle gap from its time.
func (s *Store) MarkLastMessage(key, messageID string) error {
	s.mu.Lock()
	conv := s.data.Conversations[key]
	conv.LastMsgID = messageID
	conv.LastMsgAt = time.Now().UnixMilli()
	conv.UpdatedAt = time.Now().UnixMilli()
	s.data.Conversations[key] = conv
	err := s.saveLocked()
	s.mu.Unlock()
	return err
}

// ResolveRoute returns the conversation bound to one chat-local typed surface id.
func (s *Store) ResolveRoute(chatID, kind, id string) (conversationID string, ok bool) {
	if chatID == "" || kind == "" || id == "" {
		return "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	binding, ok := s.data.Routes[chatID][routeKey(kind, id)]
	return binding.ConversationID, ok && binding.ConversationID != ""
}

// BindRoute persists one chat-local typed surface id -> conversation association.
func (s *Store) BindRoute(chatID, kind, id, conversationID string) error {
	if chatID == "" {
		return errors.New("empty route chat id")
	}
	if kind == "" {
		return errors.New("empty route kind")
	}
	if id == "" {
		return errors.New("empty route id")
	}
	if conversationID == "" {
		return errors.New("empty route conversation id")
	}
	s.mu.Lock()
	if s.data.Routes[chatID] == nil {
		s.data.Routes[chatID] = map[string]RouteBinding{}
	}
	s.data.Routes[chatID][routeKey(kind, id)] = RouteBinding{
		ConversationID: conversationID,
		UpdatedAt:      time.Now().UnixMilli(),
	}
	err := s.saveLocked()
	s.mu.Unlock()
	return err
}

func routeKey(kind, id string) string {
	return kind + ":" + id
}

func (s *Store) saveLocked() error {
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".state-*.json")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		return err
	}
	return os.Rename(tmpPath, s.path)
}
