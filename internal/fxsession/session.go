package fxsession

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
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

// Status is a snapshot for /status.
type Status struct {
	Workspace string
	SessionID string
	Model     string
	Provider  string
	Busy      bool
}

type activeTurn struct {
	cancelled atomic.Bool
	onChunk   func(string)
}

func (t *activeTurn) markCancelled() { t.cancelled.Store(true) }

const feishuSystemPrompt = `你在飞书聊天中与用户对话。需要用户确认、选择、单选、多选或补充信息时，优先调用 MCP 工具 ask_user（飞书交互卡片，支持点击按钮、多选与文字回复），不要调用内置 ask_user_question（它在飞书桥接中不可用）。问题与选项要简短清晰；开放式问题可以不提供 options，让用户直接回复文字。

每条用户消息前会由桥接附带一个 [飞书消息上下文] 块，字段含义如下：
- message_id：当前这条飞书消息的 message_id（通常 om_ 开头）。要获取/引用/回复当前消息时使用它。
- chat_id：当前单聊或群聊的 chat_id（oc_ 开头）。要查询群信息或群聊天记录时使用它。
- chat_name：群或会话名称，仅辅助识别，不保证唯一。
- chat_mode：群模式/消息形式（如 group/chat 普通群、group/thread 话题形式群、topic 等），仅辅助判断。
- chat_type：聊天类型，p2p 表示单聊，group 表示群聊。
- sender_open_id：当前发送者的 open_id（ou_ 开头）。
- thread_id：话题 ID（通常 omt_ 开头）；消息属于话题时才有。
- root_id：回复链或话题的根消息 ID（om_ 开头）；消息是回复时才有。
- parent_id：当前消息直接回复的父消息 ID（om_ 开头）；消息是回复时才有。
- quoted_message_id：当前消息引用的消息 ID（om_ 开头）；消息带引用时才有。
- topic_root_id：本会话已注入的话题根消息 ID（om_ 开头），仅注入时出现。

这些 ID 可直接用于飞书 OpenAPI 或 lark-* skills / lark-cli，例如：
- 用 message_id 或 quoted_message_id 获取/查询单条消息内容（引用卡片、合并转发等）
- 用 chat_id 查询群信息、群名称或群历史消息
- 用 thread_id 或 root_id 查询话题/回复链上下文
当引用卡片只有占位内容、上下文不足、需要历史消息或无法判断群/话题时，应先根据上述 ID 主动查询飞书上下文，不要凭空猜测；如果缺少必要 ID 或查询失败，明确告诉用户缺少什么线索。`

// Session binds one Feishu conversation to one long-lived `fx acp` process and
// its persisted fx session id.
type Session struct {
	Key       string
	Workspace string
	FXBin     string
	Mode      string
	MCPURL    string
	// ExtraMCPServers are explicit ACP mcpServers entries (filtered profile
	// servers) passed alongside the bridge's own feishu server.
	ExtraMCPServers   []map[string]any
	ProfileMCPServers bool
	ExtraSystemPrompt string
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

type configOption struct {
	ID           string `json:"id"`
	CurrentValue string `json:"currentValue"`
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
		s.sessionID = conv.SessionID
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
		loadCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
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
	systemPrompt := feishuSystemPrompt
	if extra := strings.TrimSpace(s.ExtraSystemPrompt); extra != "" {
		systemPrompt += "\n\n" + extra
	}
	newParams["systemPrompt"] = []any{
		map[string]any{"type": "text", "text": systemPrompt},
	}
	newParams["systemPromptMode"] = "append"
	newCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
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
	if err := s.store.Set(s.Key, state.Conversation{SessionID: s.sessionID, Workspace: s.Workspace}); err != nil {
		s.logf("save state: %v", err)
	}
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
		switch opt.ID {
		case "model":
			s.model = opt.CurrentValue
		case "provider":
			s.provider = opt.CurrentValue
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
		s.turnMu.Unlock()
		if turn != nil {
			turn.onChunk(u.Content.Text)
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

// Prompt runs one turn and returns the final stop reason. onChunk receives
// streamed assistant text deltas. images are sent as ACP image content blocks.
func (s *Session) Prompt(ctx context.Context, text string, images []Image, onChunk func(string)) (PromptResult, error) {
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

	blocks := make([]any, 0, 1+len(images))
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
	if len(blocks) == 0 {
		blocks = append(blocks, map[string]any{"type": "text", "text": ""})
	}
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

// Cancel asks the running turn to stop. It returns false when idle.
func (s *Session) Cancel() bool {
	s.turnMu.Lock()
	turn := s.active
	sessionID := s.sessionID
	s.turnMu.Unlock()
	if turn == nil {
		return false
	}
	s.procMu.Lock()
	p := s.proc
	s.procMu.Unlock()
	if p != nil && sessionID != "" {
		_ = p.Notify("session/cancel", map[string]any{"sessionId": sessionID})
	}
	turn.markCancelled()
	return true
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

// SetWorkspace changes the workspace used for the next fx session.
func (s *Session) SetWorkspace(workspace string) {
	s.procMu.Lock()
	s.Workspace = workspace
	s.procMu.Unlock()
	_ = s.store.Set(s.Key, state.Conversation{Workspace: workspace})
}

func (s *Session) Status() Status {
	s.procMu.Lock()
	st := Status{
		Workspace: s.Workspace,
		SessionID: s.sessionID,
		Model:     s.model,
		Provider:  s.provider,
	}
	s.procMu.Unlock()
	s.turnMu.Lock()
	st.Busy = s.active != nil
	s.turnMu.Unlock()
	return st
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
