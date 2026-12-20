package state

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/BurntSushi/toml"
)

// GroupReplyMode is one persisted group-level reply mode override.
type GroupReplyMode struct {
	ChatID      string `toml:"chat_id"`
	MentionOnly bool   `toml:"mention_only"`
}

// GroupSessionMode is one persisted group session-mode override: "topic"
// (default: each @ opens its own topic session) or "shared" (one chat-wide
// session, /new resets).
type GroupSessionMode struct {
	ChatID string `toml:"chat_id"`
	Mode   string `toml:"mode"`
}

// GroupQueuePolicy is one persisted queue-policy override: "steer" (forward
// busy-turn messages into the running turn), "interrupt" (cancel the running
// turn) or "wait" (queue behind it).
type GroupQueuePolicy struct {
	ChatID string `toml:"chat_id"`
	Policy string `toml:"policy"`
}

// ChatProvider is one persisted chat-level model provider choice: every new
// fx session of that chat starts on it, unless an app-level default or fx's
// own default applies because no choice exists.
type ChatProvider struct {
	ChatID   string `toml:"chat_id"`
	Provider string `toml:"provider"`
}

// ChatModel is one persisted chat-level model choice: every new fx session of
// that chat starts on it, unless an app-level default or the provider's own
// default applies because no choice exists.
type ChatModel struct {
	ChatID string `toml:"chat_id"`
	Model  string `toml:"model"`
}

// ReplyModeStore persists group-level reply modes, session modes, queue
// policies and model provider/model choices in replymodes.toml next to the
// state file, mirroring the bypasses.toml pattern. A chat id present in the
// reply-mode store overrides the configured groupPolicy: mention_only=true
// answers only @-mentions, false answers everything (open); a missing entry
// follows the configuration. Session modes live in a separate table and
// default to "topic". The provider and model tables hold the chat-level
// /provider and /model choices, and app_provider / app_model the app-level
// /provider global and /model global defaults.
type ReplyModeStore struct {
	mu          sync.Mutex
	path        string
	modes       map[string]bool
	sessions    map[string]string
	policies    map[string]string
	providers   map[string]string
	models      map[string]string
	appProvider string
	appModel    string
	loadErr     error
}

// OpenReplyModes loads the persisted group reply/session modes. A missing file
// starts empty; a broken file keeps modes empty and refuses writes.
func OpenReplyModes(path string) (*ReplyModeStore, error) {
	s := &ReplyModeStore{
		path:      path,
		modes:     map[string]bool{},
		sessions:  map[string]string{},
		policies:  map[string]string{},
		providers: map[string]string{},
		models:    map[string]string{},
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return s, nil
		}
		s.loadErr = err
		return s, nil
	}
	var parsed struct {
		Modes        []GroupReplyMode   `toml:"mode"`
		SessionModes []GroupSessionMode `toml:"session_mode"`
		QueuePolicy  []GroupQueuePolicy `toml:"queue_policy"`
		Providers    []ChatProvider     `toml:"provider"`
		Models       []ChatModel        `toml:"model"`
		AppProvider  string             `toml:"app_provider"`
		AppModel     string             `toml:"app_model"`
	}
	if err := toml.Unmarshal(raw, &parsed); err != nil {
		s.loadErr = fmt.Errorf("parse %s: %w", path, err)
		return s, nil
	}
	for _, mode := range parsed.Modes {
		if mode.ChatID != "" {
			s.modes[mode.ChatID] = mode.MentionOnly
		}
	}
	for _, mode := range parsed.SessionModes {
		if mode.ChatID != "" && (mode.Mode == "topic" || mode.Mode == "shared") {
			s.sessions[mode.ChatID] = mode.Mode
		}
	}
	for _, policy := range parsed.QueuePolicy {
		if policy.ChatID != "" && validQueuePolicy(policy.Policy) {
			s.policies[policy.ChatID] = policy.Policy
		}
	}
	for _, provider := range parsed.Providers {
		if provider.ChatID != "" && provider.Provider != "" {
			s.providers[provider.ChatID] = provider.Provider
		}
	}
	for _, model := range parsed.Models {
		if model.ChatID != "" && model.Model != "" {
			s.models[model.ChatID] = model.Model
		}
	}
	s.appProvider = parsed.AppProvider
	s.appModel = parsed.AppModel
	return s, nil
}

func validQueuePolicy(policy string) bool {
	return policy == "wait" || policy == "steer" || policy == "interrupt"
}

// LoadErr reports why the persisted file could not be read; writes are
// refused while it is set.
func (s *ReplyModeStore) LoadErr() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadErr
}

// Get returns the group reply mode for chatID and whether an override exists.
func (s *ReplyModeStore) Get(chatID string) (mentionOnly, set bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.modes[chatID]
	return v, ok
}

// SessionMode returns the persisted session-mode override for chatID
// ("topic" / "shared") and whether one exists.
func (s *ReplyModeStore) SessionMode(chatID string) (mode string, set bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	mode, set = s.sessions[chatID]
	return mode, set
}

// SetSessionMode persists the group session-mode override for chatID.
func (s *ReplyModeStore) SetSessionMode(chatID, mode string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return s.loadErr
	}
	if mode != "topic" && mode != "shared" {
		return fmt.Errorf("invalid session mode %q (want topic or shared)", mode)
	}
	s.sessions[chatID] = mode
	return s.writeLocked()
}

// QueuePolicy returns the persisted queue-policy override for chatID
// ("wait" / "steer" / "interrupt") and whether one exists.
func (s *ReplyModeStore) QueuePolicy(chatID string) (policy string, set bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	policy, set = s.policies[chatID]
	return policy, set
}

// Provider returns the persisted chat-level provider choice for chatID and
// whether one exists.
func (s *ReplyModeStore) Provider(chatID string) (provider string, set bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	provider, set = s.providers[chatID]
	return provider, set
}

// SetProvider persists the chat-level provider choice for chatID.
func (s *ReplyModeStore) SetProvider(chatID, provider string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return s.loadErr
	}
	if chatID == "" {
		return fmt.Errorf("empty chat id")
	}
	if provider == "" {
		return fmt.Errorf("empty provider")
	}
	s.providers[chatID] = provider
	return s.writeLocked()
}

// ClearProvider removes the chat-level provider choice, so the chat falls
// back to the app-level default or fx's own default.
func (s *ReplyModeStore) ClearProvider(chatID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return s.loadErr
	}
	if _, ok := s.providers[chatID]; !ok {
		return nil
	}
	delete(s.providers, chatID)
	return s.writeLocked()
}

// AppProvider returns the persisted app-level default provider and whether
// one exists.
func (s *ReplyModeStore) AppProvider() (provider string, set bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.appProvider, s.appProvider != ""
}

// Model returns the persisted chat-level model choice for chatID and whether
// one exists.
func (s *ReplyModeStore) Model(chatID string) (model string, set bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	model, set = s.models[chatID]
	return model, set
}

// SetModel persists the chat-level model choice for chatID.
func (s *ReplyModeStore) SetModel(chatID, model string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return s.loadErr
	}
	if chatID == "" {
		return fmt.Errorf("empty chat id")
	}
	if model == "" {
		return fmt.Errorf("empty model")
	}
	s.models[chatID] = model
	return s.writeLocked()
}

// ClearModel removes the chat-level model choice, so the chat falls back to
// the app-level default or the provider's own default.
func (s *ReplyModeStore) ClearModel(chatID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return s.loadErr
	}
	if _, ok := s.models[chatID]; !ok {
		return nil
	}
	delete(s.models, chatID)
	return s.writeLocked()
}

// AppModel returns the persisted app-level default model and whether one
// exists.
func (s *ReplyModeStore) AppModel() (model string, set bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.appModel, s.appModel != ""
}

// SetAppModel persists the app-level default model.
func (s *ReplyModeStore) SetAppModel(model string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return s.loadErr
	}
	if model == "" {
		return fmt.Errorf("empty model")
	}
	s.appModel = model
	return s.writeLocked()
}

// ClearAppModel removes the app-level default model.
func (s *ReplyModeStore) ClearAppModel() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return s.loadErr
	}
	if s.appModel == "" {
		return nil
	}
	s.appModel = ""
	return s.writeLocked()
}

// SetAppProvider persists the app-level default provider.
func (s *ReplyModeStore) SetAppProvider(provider string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return s.loadErr
	}
	if provider == "" {
		return fmt.Errorf("empty provider")
	}
	s.appProvider = provider
	return s.writeLocked()
}

// ClearAppProvider removes the app-level default provider.
func (s *ReplyModeStore) ClearAppProvider() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return s.loadErr
	}
	if s.appProvider == "" {
		return nil
	}
	s.appProvider = ""
	return s.writeLocked()
}

// SetQueuePolicy persists the queue-policy override for chatID.
func (s *ReplyModeStore) SetQueuePolicy(chatID, policy string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return s.loadErr
	}
	if !validQueuePolicy(policy) {
		return fmt.Errorf("invalid queue policy %q (want wait, steer or interrupt)", policy)
	}
	s.policies[chatID] = policy
	return s.writeLocked()
}

// Set persists the group reply mode override for chatID.
func (s *ReplyModeStore) Set(chatID string, mentionOnly bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return s.loadErr
	}
	s.modes[chatID] = mentionOnly
	return s.writeLocked()
}

// Clear removes the group reply mode override, so the chat follows its
// configured groupPolicy again.
func (s *ReplyModeStore) Clear(chatID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return s.loadErr
	}
	if _, ok := s.modes[chatID]; !ok {
		return nil
	}
	delete(s.modes, chatID)
	return s.writeLocked()
}

// writeLocked persists the store; s.mu must be held.
func (s *ReplyModeStore) writeLocked() error {
	out := make([]GroupReplyMode, 0, len(s.modes))
	for chatID, mentionOnly := range s.modes {
		out = append(out, GroupReplyMode{ChatID: chatID, MentionOnly: mentionOnly})
	}
	sessions := make([]GroupSessionMode, 0, len(s.sessions))
	for chatID, mode := range s.sessions {
		sessions = append(sessions, GroupSessionMode{ChatID: chatID, Mode: mode})
	}
	policies := make([]GroupQueuePolicy, 0, len(s.policies))
	for chatID, policy := range s.policies {
		policies = append(policies, GroupQueuePolicy{ChatID: chatID, Policy: policy})
	}
	providers := make([]ChatProvider, 0, len(s.providers))
	for chatID, provider := range s.providers {
		providers = append(providers, ChatProvider{ChatID: chatID, Provider: provider})
	}
	models := make([]ChatModel, 0, len(s.models))
	for chatID, model := range s.models {
		models = append(models, ChatModel{ChatID: chatID, Model: model})
	}
	raw, err := toml.Marshal(map[string]any{
		"mode":         out,
		"session_mode": sessions,
		"queue_policy": policies,
		"provider":     providers,
		"model":        models,
		"app_provider": s.appProvider,
		"app_model":    s.appModel,
	})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}
