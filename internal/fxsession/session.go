package fxsession

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fx-lark/internal/state"
)

// PromptResult is the outcome of one ACP session/prompt turn.
type PromptResult struct {
	SessionID  string
	StopReason string
	Text       string
}

// SteerResult reports how fx completed a steering prompt. Delivery is
// "absorbed" when the running turn consumed it and "dropped" when it did not.
type SteerResult struct {
	StopReason string
	Delivery   string
}

// Status is a snapshot for /status.
type Status struct {
	Workspace string
	SessionID string
	Model     string
	Provider  string
	Providers []Choice
	Models    []Choice
	Busy      bool
}

// Choice is one selectable value of a session config option, as fx lists it
// in configOptions (e.g. the provider picker's entries).
type Choice struct {
	Value string
	Name  string
}

type activeTurn struct {
	cancelled atomic.Bool
	onChunk   func(string)
	// lastMessageID is the ACP message id of the previous chunk; fx starts a
	// new id when a different message begins. Guarded by Session.turnMu.
	lastMessageID string
	sawText       bool
}

func (t *activeTurn) markCancelled() { t.cancelled.Store(true) }

// paragraphBreakBefore separates chunks of different agent messages: fx
// switches the ACP messageId when a new message starts, and those texts open
// with a single line break that Feishu card markdown would collapse into the
// previous line. The break is injected here so the streamed text a reply
// renders keeps real paragraph boundaries. Called with Session.turnMu held.
func (t *activeTurn) paragraphBreakBefore(messageID, text string) string {
	if t.sawText && messageID != "" && t.lastMessageID != "" && messageID != t.lastMessageID {
		switch {
		case strings.HasPrefix(text, "\n\n"):
		case strings.HasPrefix(text, "\n"):
			text = "\n" + text
		default:
			text = "\n\n" + text
		}
	}
	t.lastMessageID = messageID
	t.sawText = true
	return text
}

// Session binds one Feishu conversation to one long-lived `fx acp` process and
// its persisted fx session id.
type Session struct {
	Key       string
	Workspace string
	FXBin     string
	Mode      string
	MCPURL    string
	// CapabilityPlanKey is persisted beside SessionID. A saved session is loaded
	// only when its plan fingerprint matches; missing legacy fingerprints are
	// intentionally treated as untrusted and start a new context.
	CapabilityPlanKey string
	// AppName is the fx-lark app that owns this session; it is persisted with
	// the binding so `fx-lark chat --agent` can route to the owning app.
	AppName string
	// ExtraMCPServers are explicit ACP mcpServers entries (filtered profile
	// servers) passed alongside the bridge's own feishu server.
	ExtraMCPServers   []map[string]any
	ProfileMCPServers bool
	SystemPrompt      string
	ExtraEnv          []string
	store             *state.Store
	logf              func(format string, args ...any)
	debugf            func(format string, args ...any)

	promptMu sync.Mutex

	procMu    sync.Mutex
	proc      *Proc
	sessionID string
	model     string
	provider  string
	providers []Choice
	models    []Choice
	// chosenProvider / chosenModel are what future fx sessions of this
	// conversation start on. The bridge computes them from its chat- and
	// app-level settings (and a live switch refreshes them from fx's
	// canonical reply); the Session only carries them in memory across /new
	// and reap, re-applying them to every new fx session — the terminal app
	// keeps such a selection at its app layer, but ACP session/new takes no
	// provider or model, so the client must carry it.
	chosenProvider string
	chosenModel    string

	turnMu sync.Mutex
	active *activeTurn
	text   string // accumulated text of the current turn (for diagnostics)
}

func New(key, workspace, fxBin, mode string, store *state.Store, logf, debugf func(string, ...any)) *Session {
	if logf == nil {
		logf = log.Printf
	}
	if debugf == nil {
		debugf = func(string, ...any) {}
	}
	return &Session{
		Key:       key,
		Workspace: workspace,
		FXBin:     fxBin,
		Mode:      mode,
		store:     store,
		logf:      logf,
		debugf:    debugf,
	}
}

type configOptionValue struct {
	Value string `json:"value"`
	Name  string `json:"name"`
}

type configOption struct {
	ID           string              `json:"id"`
	CurrentValue string              `json:"currentValue"`
	Options      []configOptionValue `json:"options"`
}

type sessionSetupResult struct {
	SessionID     string         `json:"sessionId"`
	ConfigOptions []configOption `json:"configOptions"`
}

func (s *Session) ensureProc(ctx context.Context) (*Proc, error) {
	s.procMu.Lock()
	defer s.procMu.Unlock()

	if s.proc != nil {
		return s.proc, nil
	}

	p, err := StartProc(s.FXBin, s.Workspace, s.Mode, s.ExtraEnv, s.debugf)
	if err != nil {
		return nil, err
	}
	p.SetOnUpdate(s.handleUpdate)
	p.SetOnExit(func(exitErr error) {
		s.procMu.Lock()
		if s.proc == p {
			s.proc = nil
		}
		s.procMu.Unlock()
		if exitErr != nil {
			s.debugf("fx acp exited: %v", exitErr)
		}
	})

	initCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if _, err := p.Request(initCtx, "initialize", map[string]any{
		"protocolVersion": 1,
		"clientCapabilities": map[string]any{
			// Receive fx notices as their own `notice` updates instead of
			// having them interleaved into agent_message_chunk text.
			"session": map[string]any{"notices": map[string]any{}},
		},
		"clientInfo": map[string]any{"name": "fx-lark", "version": "0.1.0"},
		"_meta":      map[string]any{"fx": map[string]any{"terminal": false}},
	}); err != nil {
		p.Close()
		return nil, fmt.Errorf("fx acp initialize: %w", err)
	}

	conv := s.store.Get(s.Key)
	if s.sessionID == "" && conv.SessionID != "" {
		if conv.CapabilityPlanKey == s.CapabilityPlanKey && s.CapabilityPlanKey != "" {
			s.sessionID = conv.SessionID
		} else {
			s.logf("saved fx session plan mismatch; starting a new session (%s)", s.Key)
			_ = s.store.DeleteSession(s.Key)
			conv.SessionID = ""
		}
	}
	if s.Workspace == "" && conv.Workspace != "" {
		s.Workspace = conv.Workspace
	}

	mcpServers := []any{}
	if s.MCPURL != "" {
		mcpServers = append(mcpServers, map[string]any{
			"type":    "http",
			"name":    "feishu",
			"url":     s.MCPURL,
			"headers": []any{},
		})
	}
	for _, server := range s.ExtraMCPServers {
		mcpServers = append(mcpServers, server)
	}

	// ACP treats a request's mcpServers list as authoritative: without this
	// flag fx would ignore the user's profile MCP servers (~/.fx/mcp.json)
	// and only expose the bridge's own server (plus project .mcp.json).
	meta := map[string]any{
		"fx": map[string]any{"profileMcpServers": s.ProfileMCPServers},
	}

	// Try to restore the saved fx session first.
	if s.sessionID != "" {
		savedID := s.sessionID
		loadCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		raw, err := p.Request(loadCtx, "session/load", map[string]any{
			"sessionId":  savedID,
			"cwd":        s.Workspace,
			"mcpServers": mcpServers,
			"_meta":      meta,
		})
		cancel()
		if err == nil {
			s.parseSetupResult(raw, savedID)
			s.proc = p
			s.debugf("session %s loaded (%s)", savedID, s.Key)
			return p, nil
		}
		s.logf("load fx session %s failed: %v; starting a new session", savedID, err)
		s.sessionID = ""
	}

	newParams := map[string]any{
		"cwd":        s.Workspace,
		"mcpServers": mcpServers,
		"_meta":      meta,
	}
	if prompt := strings.TrimSpace(s.SystemPrompt); prompt != "" {
		newParams["systemPrompt"] = []any{
			map[string]any{"type": "text", "text": prompt},
		}
		newParams["systemPromptMode"] = "append"
	}
	newCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	raw, err := p.Request(newCtx, "session/new", newParams)
	cancel()
	if err != nil {
		p.Close()
		return nil, fmt.Errorf("fx acp session/new: %w", err)
	}
	var res sessionSetupResult
	if err := json.Unmarshal(raw, &res); err != nil || res.SessionID == "" {
		p.Close()
		return nil, fmt.Errorf("fx acp session/new: missing sessionId")
	}
	s.sessionID = res.SessionID
	s.parseSetupResult(raw, res.SessionID)
	s.proc = p
	// Merge into the existing binding so TopicRootID and App survive a
	// session/new within the same conversation.
	binding := s.store.Get(s.Key)
	binding.SessionID = s.sessionID
	binding.CapabilityPlanKey = s.CapabilityPlanKey
	binding.Workspace = s.Workspace
	if s.AppName != "" {
		binding.App = s.AppName
	}
	if err := s.store.Set(s.Key, binding); err != nil {
		s.logf("save state: %v", err)
	}
	// The conversation's provider and model choices must survive /new:
	// session/new starts on fx's defaults, so they are re-applied here. The
	// provider goes first, and the model choice is then re-validated against
	// the settled provider's picker: fx commits format-valid models even when
	// the provider would refuse them at prompt time (HTTP 400 Unknown Model),
	// so an unsupported choice is dropped in favor of the provider's own
	// default. A failed re-apply is logged and retried on the next new
	// session.
	applyChoice := func(configID, value, current string) {
		if value == "" || value == current {
			return
		}
		applyCtx, applyCancel := context.WithTimeout(ctx, 90*time.Second)
		applyErr := s.requestConfigOption(applyCtx, p, configID, value)
		applyCancel()
		if applyErr != nil {
			s.logf("re-apply %s %s on new fx session: %v", configID, value, applyErr)
		}
	}
	applyChoice("provider", s.chosenProvider, s.provider)
	s.dropUnsupportedPreferredModel()
	applyChoice("model", s.chosenModel, s.model)
	s.logf("new fx session %s (%s) workspace=%s", s.sessionID, s.Key, s.Workspace)
	return p, nil
}

func (s *Session) parseSetupResult(raw json.RawMessage, sessionID string) {
	var res sessionSetupResult
	if json.Unmarshal(raw, &res) != nil {
		return
	}
	if res.SessionID != "" {
		s.sessionID = res.SessionID
	} else if sessionID != "" {
		s.sessionID = sessionID
	}
	for _, opt := range res.ConfigOptions {
		choices := make([]Choice, 0, len(opt.Options))
		for _, value := range opt.Options {
			choices = append(choices, Choice{Value: value.Value, Name: value.Name})
		}
		switch opt.ID {
		case "model":
			s.model = opt.CurrentValue
			s.models = choices
		case "provider":
			s.provider = opt.CurrentValue
			s.providers = choices
		}
	}
}

func (s *Session) handleUpdate(u SessionUpdate) {
	switch u.SessionUpdate {
	case "agent_message_chunk":
		if u.Content.Text == "" {
			return
		}
		if u.Content.Type != "" && u.Content.Type != "text" {
			return
		}
		s.turnMu.Lock()
		turn := s.active
		text := u.Content.Text
		if turn != nil {
			text = turn.paragraphBreakBefore(u.MessageID, u.Content.Text)
		}
		s.turnMu.Unlock()
		if turn != nil {
			turn.onChunk(text)
		}
	case "config_option_update":
		// Model changes made inside fx are not critical here.
	}
}

// Connect starts the `fx acp` process and restores or creates an fx session
// without running a turn.
func (s *Session) Connect(ctx context.Context) error {
	_, err := s.ensureProc(ctx)
	return err
}

// Image is one base64-encoded image attached to a prompt turn.
type Image struct {
	MimeType string
	Data     string
}

// File is one locally saved file attached to a prompt turn. Path is sent as a
// file:// resource URI; Text carries file contents (or a short description for
// binary files) so the model can see it directly.
type File struct {
	Name     string
	Path     string
	MIMEType string
	Text     string
}

// Prompt runs one turn and returns the final stop reason. onChunk receives
// streamed assistant text deltas. images/files are sent as ACP image/resource
// content blocks.
func (s *Session) Prompt(ctx context.Context, text string, images []Image, files []File, onChunk func(string)) (PromptResult, error) {
	s.promptMu.Lock()
	defer s.promptMu.Unlock()

	p, err := s.ensureProc(ctx)
	if err != nil {
		return PromptResult{}, err
	}
	if onChunk == nil {
		onChunk = func(string) {}
	}
	turn := &activeTurn{onChunk: onChunk}
	s.turnMu.Lock()
	s.active = turn
	sessionID := s.sessionID
	s.text = ""
	s.turnMu.Unlock()

	defer func() {
		s.turnMu.Lock()
		if s.active == turn {
			s.active = nil
		}
		s.turnMu.Unlock()
	}()

	blocks := promptBlocks(text, images, files)
	raw, err := p.Request(ctx, "session/prompt", map[string]any{
		"sessionId": sessionID,
		"prompt":    blocks,
	})
	if err != nil {
		if ctx.Err() != nil {
			_ = p.Notify("session/cancel", map[string]any{"sessionId": sessionID})
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return PromptResult{SessionID: sessionID, StopReason: "cancelled"}, nil
		}
		return PromptResult{SessionID: sessionID}, err
	}
	var res struct {
		StopReason string `json:"stopReason"`
	}
	_ = json.Unmarshal(raw, &res)
	if res.StopReason == "" && turn.cancelled.Load() {
		res.StopReason = "cancelled"
	}
	return PromptResult{SessionID: sessionID, StopReason: res.StopReason}, nil
}

func promptBlocks(text string, images []Image, files []File) []any {
	blocks := make([]any, 0, 1+len(images)+len(files))
	if text != "" {
		blocks = append(blocks, map[string]any{"type": "text", "text": text})
	}
	for _, image := range images {
		if image.MimeType == "" || image.Data == "" {
			continue
		}
		blocks = append(blocks, map[string]any{
			"type":     "image",
			"mimeType": image.MimeType,
			"data":     image.Data,
		})
	}
	for _, file := range files {
		resource := map[string]any{}
		if file.Path != "" {
			uri := url.URL{Scheme: "file", Path: file.Path}
			resource["uri"] = uri.String()
		}
		if file.MIMEType != "" {
			resource["mimeType"] = file.MIMEType
		}
		if file.Text != "" {
			resource["text"] = file.Text
		}
		if len(resource) == 0 {
			continue
		}
		blocks = append(blocks, map[string]any{
			"type":     "resource",
			"resource": resource,
		})
	}
	if len(blocks) == 0 {
		blocks = append(blocks, map[string]any{"type": "text", "text": ""})
	}
	return blocks
}

// Cancel asks the running turn to stop. It returns false when idle.
func (s *Session) Cancel() bool {
	s.turnMu.Lock()
	turn := s.active
	s.turnMu.Unlock()
	if turn == nil {
		return false
	}
	s.procMu.Lock()
	p := s.proc
	sessionID := s.sessionID
	s.procMu.Unlock()
	if p != nil && sessionID != "" {
		_ = p.Notify("session/cancel", map[string]any{"sessionId": sessionID})
	}
	turn.markCancelled()
	return true
}

// SteerContext forwards input into the running turn as an fx steering prompt
// and waits for its final delivery result. The caller owns goroutine lifetime
// and cancellation; submitted is false only when no active turn/process could
// accept the request before any write was attempted.
func (s *Session) SteerContext(ctx context.Context, text string, images []Image, files []File) (result SteerResult, submitted bool, err error) {
	s.turnMu.Lock()
	turn := s.active
	s.turnMu.Unlock()
	if turn == nil || strings.TrimSpace(text) == "" {
		return SteerResult{}, false, nil
	}
	s.procMu.Lock()
	p := s.proc
	sessionID := s.sessionID
	s.procMu.Unlock()
	if p == nil || sessionID == "" {
		return SteerResult{}, false, nil
	}
	blocks := promptBlocks(text, images, files)
	raw, submitted, err := p.RequestWithSubmission(ctx, "session/prompt", map[string]any{
		"sessionId": sessionID,
		"prompt":    blocks,
		"_meta":     map[string]any{"fx": map[string]any{"steer": true}},
	})
	if err != nil {
		return SteerResult{}, submitted, err
	}
	var wire struct {
		StopReason string `json:"stopReason"`
		Meta       struct {
			FX struct {
				Steering string `json:"steering"`
			} `json:"fx"`
		} `json:"_meta"`
	}
	if json.Unmarshal(raw, &wire) != nil {
		return SteerResult{}, true, errors.New("invalid steering response")
	}
	return SteerResult{StopReason: wire.StopReason, Delivery: wire.Meta.FX.Steering}, true, nil
}

// Reset ends the current fx session and forgets its persisted binding.
func (s *Session) Reset(ctx context.Context) {
	s.promptMu.Lock()
	defer s.promptMu.Unlock()

	s.procMu.Lock()
	p := s.proc
	sessionID := s.sessionID
	s.proc = nil
	s.sessionID = ""
	s.model = ""
	s.provider = ""
	s.providers = nil
	s.models = nil
	s.procMu.Unlock()

	if p != nil {
		if sessionID != "" {
			closeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			_, _ = p.Request(closeCtx, "session/close", map[string]any{"sessionId": sessionID})
			cancel()
		}
		p.Close()
	}
	if err := s.store.DeleteSession(s.Key); err != nil {
		s.logf("clear session state: %v", err)
	}
	s.logf("session reset (%s)", s.Key)
}

// ReplaceCapabilityPlan installs capability settings for the next fx process
// and always discards the old fx session and persisted binding. Capability
// boundaries must not share model context; workspace and preferred
// provider/model settings remain on the Session object.
func (s *Session) ReplaceCapabilityPlan(planKey string, profileAll bool, extraServers []map[string]any, systemPrompt, mcpURL string, extraEnv []string) {
	s.Reset(context.Background())
	s.procMu.Lock()
	s.CapabilityPlanKey = planKey
	s.ProfileMCPServers = profileAll
	s.ExtraMCPServers = extraServers
	s.SystemPrompt = systemPrompt
	s.MCPURL = mcpURL
	s.ExtraEnv = extraEnv
	s.procMu.Unlock()
}

// SetWorkspace changes the workspace used for the next fx session.
func (s *Session) SetWorkspace(workspace string) {
	s.procMu.Lock()
	s.Workspace = workspace
	s.procMu.Unlock()
	conv := s.store.Get(s.Key)
	conv.Workspace = workspace
	if s.AppName != "" {
		conv.App = s.AppName
	}
	_ = s.store.Set(s.Key, conv)
}

func (s *Session) Status() Status {
	s.procMu.Lock()
	providers := make([]Choice, len(s.providers))
	copy(providers, s.providers)
	models := make([]Choice, len(s.models))
	copy(models, s.models)
	st := Status{
		Workspace: s.Workspace,
		SessionID: s.sessionID,
		Model:     s.model,
		Provider:  s.provider,
		Providers: providers,
		Models:    models,
	}
	s.procMu.Unlock()
	s.turnMu.Lock()
	st.Busy = s.active != nil
	s.turnMu.Unlock()
	return st
}

// SetProvider switches the live fx session's provider via
// session/set_config_option. fx selects the target provider's saved model (or
// its first catalog model) as part of the switch, and the reply's
// configOptions refresh the provider, model and picker values tracked here.
func (s *Session) SetProvider(ctx context.Context, provider string) error {
	return s.setConfigOption(ctx, "provider", provider)
}

// SetModel switches the live fx session's model via session/set_config_option.
// fx checks the model against the active provider's capabilities and rejects
// the switch with its own error otherwise.
func (s *Session) SetModel(ctx context.Context, model string) error {
	return s.setConfigOption(ctx, "model", model)
}

// setConfigOption applies one model_config change to the live fx session.
// fx rejects non-mode config changes while a turn runs, so callers must route
// this through the conversation worker, which never overlaps a turn.
func (s *Session) setConfigOption(ctx context.Context, configID, value string) error {
	s.promptMu.Lock()
	defer s.promptMu.Unlock()

	p, err := s.ensureProc(ctx)
	if err != nil {
		return err
	}
	s.procMu.Lock()
	defer s.procMu.Unlock()
	if err := s.requestConfigOption(ctx, p, configID, value); err != nil {
		return err
	}
	switch configID {
	case "provider":
		if s.provider != "" {
			s.chosenProvider = s.provider
		}
	case "model":
		if s.model != "" {
			s.chosenModel = s.model
		}
	}
	return nil
}

// requestConfigOption sends session/set_config_option and refreshes the
// tracked config options from the reply. The caller holds procMu; fx refuses
// config changes while a turn runs.
func (s *Session) requestConfigOption(ctx context.Context, p *Proc, configID, value string) error {
	raw, err := p.Request(ctx, "session/set_config_option", map[string]any{
		"sessionId": s.sessionID,
		"configId":  configID,
		"value":     value,
	})
	if err != nil {
		return err
	}
	s.parseSetupResult(raw, s.sessionID)
	return nil
}

// dropUnsupportedPreferredModel clears the preferred model when the session's
// settled provider does not offer it in its picker. fx commits format-valid
// models on gateway and configured providers without a catalog check, so a
// stale choice would only surface as an HTTP 400 Unknown Model at prompt
// time. A choice is kept when the session exposes no picker at all. The
// caller holds procMu.
func (s *Session) dropUnsupportedPreferredModel() {
	if s.chosenModel == "" || len(s.models) == 0 {
		return
	}
	for _, choice := range s.models {
		if choice.Value == s.chosenModel {
			return
		}
	}
	s.logf("dropping preferred model %s: not offered by provider %s", s.chosenModel, s.provider)
	s.chosenModel = ""
}

// SetPreferredProvider records the provider future fx sessions of this
// conversation start on. The bridge computes it from its chat- and app-level
// settings; it does not touch the live session — SetProvider does that. The
// value survives /new and reap: ensureProc re-applies it to every new fx
// session.
func (s *Session) SetPreferredProvider(provider string) {
	s.procMu.Lock()
	s.chosenProvider = provider
	s.procMu.Unlock()
}

// PreferredProvider reports the provider future fx sessions of this
// conversation start on.
func (s *Session) PreferredProvider() string {
	s.procMu.Lock()
	defer s.procMu.Unlock()
	return s.chosenProvider
}

// SetPreferredModel records the model future fx sessions of this conversation
// start on (SetModel's counterpart for the stored preference).
func (s *Session) SetPreferredModel(model string) {
	s.procMu.Lock()
	s.chosenModel = model
	s.procMu.Unlock()
}

// PreferredModel reports the model future fx sessions of this conversation
// start on.
func (s *Session) PreferredModel() string {
	s.procMu.Lock()
	defer s.procMu.Unlock()
	return s.chosenModel
}

// ProcActive reports whether the session currently holds a live fx acp
// process. A session without a process costs nothing and is (re)spawned
// lazily on the next prompt.
func (s *Session) ProcActive() bool {
	s.procMu.Lock()
	defer s.procMu.Unlock()
	return s.proc != nil
}

func (s *Session) Close() {
	s.procMu.Lock()
	p := s.proc
	s.proc = nil
	s.procMu.Unlock()
	if p != nil {
		p.Close()
	}
}
