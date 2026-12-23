package bridge

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
	larkdispatcher "github.com/larksuite/oapi-sdk-go/v3/event/dispatcher"
	larkcallback "github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
	larkws "github.com/larksuite/oapi-sdk-go/v3/ws"

	"fx-lark/internal/ask"
	"fx-lark/internal/bypass"
	"fx-lark/internal/caps"
	"fx-lark/internal/card"
	"fx-lark/internal/config"
	"fx-lark/internal/feishu"
	"fx-lark/internal/fxsession"
	"fx-lark/internal/mcphttp"
	"fx-lark/internal/reply"
	"fx-lark/internal/skillhook"
	"fx-lark/internal/state"
)

type jobKind int

const (
	jobPrompt jobKind = iota
	jobReset
	jobWorkspace
	jobCapabilities
	jobIdleReap
	jobConfig
)

type job struct {
	kind      jobKind
	msg       *feishu.Message
	text      string
	workspace string
	plan      capabilityPlan
	configID  string
	value     string
}

type conversation struct {
	key    string
	chatID string
	// planKey is the capability plan key of the session's fx process. It is
	// only written by the serialized worker (applyCapabilities) and read by
	// message handlers; atomic avoids a data race between them.
	planKey atomic.Value
	// oldCount is the restriction count of the active plan, used to tell a
	// widening switch (keep context) from a narrowing one (reset context).
	oldCount atomic.Value
	// admin mirrors planKey == adminPlan for display and tests.
	admin atomic.Bool
	// feishuMCP records whether the session's plan allows the built-in feishu
	// ask_user MCP; request_bypass stays available regardless.
	feishuMCP atomic.Bool
	// sender is the open_id of the message the worker is currently
	// processing, used to attribute bypass requests.
	sender   atomic.Value
	mcpToken string
	sess     *fxsession.Session
	jobs     chan job

	// activeRep is the streaming reply of the running turn, stored by
	// processPrompt so a steered message can append its receipt onto the card
	// the user is already watching; nil when no turn is streaming.
	activeRep atomic.Pointer[reply.Reply]
	// steeredMsgs holds the message ids steered into the running turn; each
	// gets a short completion reply when the turn ends. Guarded by steeredMu.
	steeredMu   sync.Mutex
	steeredMsgs []string

	// lastActivity is the time of the last user-driven job (prompt, /new,
	// /workspace). Guarded by the bridge mutex; idle reaping uses it.
	lastActivity time.Time

	replyMu sync.RWMutex
	replyTo string
}

type capabilityPlan struct {
	mcpFilter       caps.Filter
	skillsFilter    caps.Filter
	profileMCP      caps.ProfileMCP
	allowedCommands []string
	deniedCommands  []string
	allowedTools    []string
	deniedTools     []string
	allowedPaths    []string
	deniedPaths     []string
	writePaths      []string
	allowedDomains  []string
	deniedDomains   []string
}

func (p capabilityPlan) policy() skillhook.Policy {
	return skillhook.Policy{
		AllowedCommands: p.allowedCommands,
		DeniedCommands:  p.deniedCommands,
		AllowedTools:    p.allowedTools,
		DeniedTools:     p.deniedTools,
		AllowedPaths:    p.allowedPaths,
		DeniedPaths:     p.deniedPaths,
		WritePaths:      p.writePaths,
		AllowedDomains:  p.allowedDomains,
		DeniedDomains:   p.deniedDomains,
	}
}

type promptAttachments struct {
	images []fxsession.Image
	files  []fxsession.File
}

func (a promptAttachments) prepend(other promptAttachments) promptAttachments {
	return promptAttachments{
		images: append(append([]fxsession.Image{}, other.images...), a.images...),
		files:  append(append([]fxsession.File{}, other.files...), a.files...),
	}
}

func (c *conversation) setReplyTarget(messageID string) {
	c.replyMu.Lock()
	c.replyTo = messageID
	c.replyMu.Unlock()
}

func (c *conversation) replyTarget() string {
	c.replyMu.RLock()
	defer c.replyMu.RUnlock()
	return c.replyTo
}

// Bridge wires Feishu long-connection events to per-conversation fx ACP sessions.
type Bridge struct {
	cfg       *config.Config
	feishu    *feishu.Client
	store     *state.Store
	logger    *log.Logger
	debugf    func(string, ...any)
	botOpenID string
	// steerWait bounds how long a steered message waits for the running
	// prompt to start accepting steers (and the poll interval). Fields so
	// tests can shorten them without racing other tests.
	steerWait  time.Duration
	steerPoll  time.Duration
	mu         sync.Mutex
	convs      map[string]*conversation
	seen       map[string]int64
	wg         sync.WaitGroup
	rootCtx    context.Context
	cancelRoot context.CancelFunc

	qMu          sync.Mutex
	qServer      *mcphttp.Server
	pendingByID  map[string]*pendingQuestion
	pendingByKey map[string]*pendingQuestion

	defaultPlan capabilityPlan
	chatPlans   map[string]capabilityPlan
	adminPlan   capabilityPlan
	bypass      *bypass.Store
	topicGrants map[string][]bypass.Grant
	// replyModes persists group-level reply modes (replymodes.toml); a chat
	// present there overrides its configured groupPolicy. topicReplyModes
	// holds per-topic overrides for this run (memory only); topics without
	// one inherit the group mode.
	replyModes      *state.ReplyModeStore
	topicReplyModes map[string]bool
	initErr         error

	chatMu    sync.Mutex
	chatCache map[string]feishu.ChatInfo
}

func New(cfg *config.Config, fc *feishu.Client, store *state.Store, logger *log.Logger) *Bridge {
	if logger == nil {
		logger = log.Default()
	}
	b := &Bridge{
		cfg:          cfg,
		feishu:       fc,
		store:        store,
		logger:       logger,
		convs:        make(map[string]*conversation),
		seen:         make(map[string]int64),
		steerWait:    3 * time.Second,
		steerPoll:    50 * time.Millisecond,
		pendingByID:  make(map[string]*pendingQuestion),
		pendingByKey: make(map[string]*pendingQuestion),
		chatCache:    make(map[string]feishu.ChatInfo),
	}
	if cfg.Debug {
		b.debugf = func(format string, args ...any) {
			logger.Printf("debug: "+format, args...)
		}
	} else {
		b.debugf = func(string, ...any) {}
	}

	b.chatPlans = make(map[string]capabilityPlan)
	b.topicGrants = make(map[string][]bypass.Grant)
	home := config.HomeDir()
	buildPlan := func(mcpSpec, skillsSpec string, allowedCommands, deniedCommands, allowedTools, deniedTools, allowedPaths, deniedPaths, writePaths, allowedDomains, deniedDomains []string) (capabilityPlan, error) {
		p := capabilityPlan{
			mcpFilter:       caps.Parse(mcpSpec),
			skillsFilter:    caps.Parse(skillsSpec),
			allowedCommands: allowedCommands,
			deniedCommands:  deniedCommands,
			allowedTools:    allowedTools,
			deniedTools:     deniedTools,
			allowedPaths:    allowedPaths,
			deniedPaths:     deniedPaths,
			writePaths:      writePaths,
			allowedDomains:  allowedDomains,
			deniedDomains:   deniedDomains,
		}
		if p.mcpFilter.IsAll() {
			p.profileMCP = caps.ProfileMCP{UseProfileAll: true}
		} else {
			plan, err := caps.BuildProfileMCP(home, p.mcpFilter)
			if err != nil {
				return capabilityPlan{}, fmt.Errorf("mcp filter: %w", err)
			}
			p.profileMCP = plan
		}
		return p, nil
	}

	defaultPlan, err := buildPlan(
		cfg.MCP, cfg.Skills,
		cfg.AllowedCommands, cfg.DeniedCommands,
		cfg.AllowedTools, cfg.DeniedTools,
		cfg.AllowedPaths, cfg.DeniedPaths, cfg.WritePaths,
		cfg.AllowedDomains, cfg.DeniedDomains,
	)
	if err != nil {
		b.initErr = err
		return b
	}
	b.defaultPlan = defaultPlan
	for chatID := range cfg.GroupOverrides {
		plan, err := buildPlan(
			cfg.MCPForChat(chatID), cfg.SkillsForChat(chatID),
			cfg.AllowedCommandsForChat(chatID), cfg.DeniedCommandsForChat(chatID),
			cfg.AllowedToolsForChat(chatID), cfg.DeniedToolsForChat(chatID),
			cfg.AllowedPathsForChat(chatID), cfg.DeniedPathsForChat(chatID), cfg.WritePathsForChat(chatID),
			cfg.AllowedDomainsForChat(chatID), cfg.DeniedDomainsForChat(chatID),
		)
		if err != nil {
			b.initErr = fmt.Errorf("chat %s: %w", chatID, err)
			return b
		}
		b.chatPlans[chatID] = plan
	}
	// Admin messages bypass the per-chat skills/tool/path/domain/command
	// policies and load MCP without chat filters (fx native profile loading,
	// which includes the built-in feishu ask_user MCP).
	adminPlan, err := buildPlan("all", "all", nil, nil, nil, nil, nil, nil, nil, nil, nil)
	if err != nil {
		b.initErr = err
		return b
	}
	b.adminPlan = adminPlan
	// Admin-approved group bypass grants persist next to the state file so
	// they survive restarts; topic grants live in b.topicGrants only.
	bypassPath := filepath.Join(filepath.Dir(cfg.StatePathFor(cfg.AppName)), "bypasses.toml")
	if bpStore, err := bypass.Open(bypassPath); err != nil {
		b.initErr = err
		return b
	} else {
		b.bypass = bpStore
		if loadErr := bpStore.LoadErr(); loadErr != nil {
			b.logger.Printf("bypass grants load failed (grants stay empty, writes refused): %v", loadErr)
		}
	}
	// Group-level reply modes persist next to the state file; topics inherit
	// them, and they adjust the chat's effective groupPolicy.
	replyModePath := filepath.Join(filepath.Dir(cfg.StatePathFor(cfg.AppName)), "replymodes.toml")
	if rmStore, err := state.OpenReplyModes(replyModePath); err != nil {
		b.initErr = err
		return b
	} else {
		b.replyModes = rmStore
		if loadErr := rmStore.LoadErr(); loadErr != nil {
			b.logger.Printf("reply modes load failed (modes stay empty, writes refused): %v", loadErr)
		}
	}
	b.topicReplyModes = map[string]bool{}
	return b
}

// groupReplyMentionOnly returns the group-level reply mode for chatID and
// whether an override exists.
func (b *Bridge) groupReplyMentionOnly(chatID string) (bool, bool) {
	return b.replyModes.Get(chatID)
}

// effectiveGroupPolicy returns the group chat's effective groupPolicy: the
// group-level reply mode override when present (mention/always mapped to
// mention/open), otherwise the configured policy.
func (b *Bridge) effectiveGroupPolicy(chatID string) string {
	if mentionOnly, set := b.groupReplyMentionOnly(chatID); set {
		if mentionOnly {
			return "mention"
		}
		return "open"
	}
	return b.cfg.GroupPolicyForChat(chatID)
}

// effectiveQueuePolicy returns how a busy conversation handles a new message
// ("wait"/"steer"/"interrupt"): /queue command override (replymodes.toml) >
// groups.<chat_id>.sessionQueuePolicy > the app's sessionQueuePolicy config.
func (b *Bridge) effectiveQueuePolicy(chatID string) string {
	if policy, set := b.replyModes.QueuePolicy(chatID); set {
		return policy
	}
	return b.cfg.SessionQueuePolicyForChat(chatID)
}

// nextTurnAction decides how a message reaches a busy conversation's fx
// session: "steer" (forward into the running turn), "interrupt" (cancel it)
// or "queue" (wait behind it). steerEligible means the message is plain text
// (fx steering accepts text content only); queueEmpty means no other prompt
// is already waiting behind the running turn.
func nextTurnAction(policy string, steerEligible, queueEmpty bool) string {
	switch policy {
	case "steer":
		if steerEligible {
			return "steer"
		}
		return "queue"
	case "interrupt":
		if queueEmpty {
			return "interrupt"
		}
		return "queue"
	default:
		return "queue"
	}
}

// effectiveSessionMode returns how the chat organizes fx sessions: "topic"
// (default: each @ opens its own topic session) or "shared" (one chat-wide
// session, /new resets). Precedence: /mode command override (replymodes.toml)
// > groups.<chat_id>.sessionMode > global sessionMode config.
func (b *Bridge) effectiveSessionMode(chatID string) string {
	if mode, set := b.replyModes.SessionMode(chatID); set {
		return mode
	}
	return b.cfg.SessionModeForChat(chatID)
}

// messageIgnored reports whether the message text matches the chat's
// ignoreMessagePatterns: case-insensitive wildcard match (* any sequence,
// ? one rune) against the whole parsed text. Matched messages are dropped
// silently before any reaction, reply, or session work.
func (b *Bridge) messageIgnored(chatID, text string) bool {
	patterns := b.cfg.IgnoreMessagePatternsForChat(chatID)
	if len(patterns) == 0 {
		return false
	}
	lower := strings.ToLower(text)
	for _, pattern := range patterns {
		if skillhook.WildcardMatch(strings.ToLower(pattern), lower) {
			return true
		}
	}
	return false
}

// topicReplyMentionOnly returns the topic-level reply mode: the in-memory
// topic override when set, otherwise the inherited group mode.
func (b *Bridge) topicReplyMentionOnly(key, chatID string) (mentionOnly bool, set bool) {
	b.mu.Lock()
	v, ok := b.topicReplyModes[key]
	b.mu.Unlock()
	if ok {
		return v, true
	}
	return b.groupReplyMentionOnly(chatID)
}

func (b *Bridge) planForChat(chatID string) capabilityPlan {
	if plan, ok := b.chatPlans[chatID]; ok {
		return plan
	}
	return b.defaultPlan
}

func (b *Bridge) anyFeishuMCPEnabled() bool {
	if b.defaultPlan.mcpFilter.Allows("feishu") {
		return true
	}
	for _, plan := range b.chatPlans {
		if plan.mcpFilter.Allows("feishu") {
			return true
		}
	}
	return false
}

func (b *Bridge) logCapabilities() {
	logPlan := func(scope string, plan capabilityPlan) {
		feishuMCP := plan.mcpFilter.Allows("feishu")
		profileCount := len(plan.profileMCP.Servers)
		b.logger.Printf("capabilities[%s]: mcp=%s (feishu=%v profileAll=%v profileSelected=%d) skills=%s (hook enforced) allowedCommands=%v deniedCommands=%v allowedTools=%v deniedTools=%v allowedPaths=%v deniedPaths=%v writePaths=%v allowedDomains=%v deniedDomains=%v",
			scope, plan.mcpFilter.String(), feishuMCP, plan.profileMCP.UseProfileAll, profileCount,
			plan.skillsFilter.String(), plan.allowedCommands, plan.deniedCommands,
			plan.allowedTools, plan.deniedTools, plan.allowedPaths, plan.deniedPaths, plan.writePaths,
			plan.allowedDomains, plan.deniedDomains)
		for _, note := range plan.profileMCP.Notes {
			b.logger.Printf("capabilities[%s]: %s", scope, note)
		}
	}
	logPlan("default", b.defaultPlan)
	chatIDs := make([]string, 0, len(b.chatPlans))
	for chatID := range b.chatPlans {
		chatIDs = append(chatIDs, chatID)
	}
	sort.Strings(chatIDs)
	for _, chatID := range chatIDs {
		logPlan("chat "+chatID, b.chatPlans[chatID])
	}
}

func (b *Bridge) Run(ctx context.Context) error {
	if b.initErr != nil {
		return b.initErr
	}
	b.logCapabilities()
	b.rootCtx, b.cancelRoot = context.WithCancel(ctx)
	defer b.cancelRoot()

	if b.idleTimeout() > 0 {
		go b.idleReaper(b.rootCtx)
	}

	if b.anyFeishuMCPEnabled() {
		if _, err := b.ensureQuestionServer(); err != nil {
			return fmt.Errorf("start loopback MCP server: %w", err)
		}
	}

	botCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	if id, err := b.feishu.BotOpenID(botCtx); err != nil {
		b.logger.Printf("warning: cannot fetch bot open_id (group mention matching falls back): %v", err)
	} else {
		b.botOpenID = id
		b.logger.Printf("bot open_id: %s", id)
	}
	cancel()

	// Subscribe explicit no-op handlers for events the app receives (reaction
	// and read receipts) but does not need; otherwise the SDK logs
	// "not found handler" errors for every such event.
	ignoreEvent := func(ctx context.Context, event any) error { return nil }
	dispatcher := larkdispatcher.NewEventDispatcher("", "").
		OnP2MessageReceiveV1(b.onMessageEvent).
		OnP2CardActionTrigger(b.onCardAction).
		OnP2MessageReactionCreatedV1(func(ctx context.Context, e *larkim.P2MessageReactionCreatedV1) error {
			return ignoreEvent(ctx, e)
		}).
		OnP2MessageReactionDeletedV1(func(ctx context.Context, e *larkim.P2MessageReactionDeletedV1) error {
			return ignoreEvent(ctx, e)
		}).
		OnP2MessageReadV1(func(ctx context.Context, e *larkim.P2MessageReadV1) error {
			return ignoreEvent(ctx, e)
		})

	wsClient := larkws.NewClient(
		b.cfg.AppID,
		b.cfg.AppSecret,
		larkws.WithEventHandler(dispatcher),
		larkws.WithDomain(b.cfg.BaseURL()),
		larkws.WithLogLevel(larkcore.LogLevelWarn),
		larkws.WithOnReady(func() {
			b.logger.Printf("feishu long connection ready (app=%s [%s] domain=%s)", b.cfg.AppID, b.cfg.AppName, b.cfg.Domain)
		}),
		larkws.WithOnReconnecting(func() { b.logger.Printf("feishu long connection reconnecting") }),
		larkws.WithOnReconnected(func() { b.logger.Printf("feishu long connection reconnected") }),
		larkws.WithOnDisconnected(func() { b.logger.Printf("feishu long connection disconnected") }),
		larkws.WithOnError(func(err error) { b.logger.Printf("feishu long connection error: %v", err) }),
	)
	err := wsClient.Start(b.rootCtx)
	b.shutdown()
	b.qMu.Lock()
	qSrv := b.qServer
	b.qServer = nil
	b.qMu.Unlock()
	if qSrv != nil {
		_ = qSrv.Close()
	}
	return err
}

func (b *Bridge) shutdown() {
	b.cancelRoot()
	done := make(chan struct{})
	go func() {
		b.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		b.logger.Printf("shutdown: timed out waiting for conversation workers")
	}
}

func (b *Bridge) onMessageEvent(ctx context.Context, e *larkim.P2MessageReceiveV1) error {
	msg := messageFromEvent(e)
	if msg == nil {
		return nil
	}
	go b.handleMessage(msg)
	return nil
}

func (b *Bridge) onCardAction(ctx context.Context, e *larkcallback.CardActionTriggerEvent) (*larkcallback.CardActionTriggerResponse, error) {
	if e == nil || e.Event == nil || e.Event.Action == nil {
		return &larkcallback.CardActionTriggerResponse{}, nil
	}
	value := e.Event.Action.Value
	action, _ := value["action"].(string)
	switch action {
	case card.StopAction:
		key, _ := value["key"].(string)
		stopped := b.cancelPendingForConversation(key, "已停止")
		if conv := b.lookupConversation(key); conv != nil && conv.sess.Cancel() {
			stopped = true
		}
		content := "当前没有进行中的处理。"
		if stopped {
			content = "已停止。"
		}
		return &larkcallback.CardActionTriggerResponse{
			Toast: &larkcallback.Toast{Type: "info", Content: content},
		}, nil
	case card.ActionAnswer, card.ActionToggle, card.ActionSubmit, card.ActionCancel:
		operator := ""
		if e.Event.Operator != nil {
			operator = e.Event.Operator.OpenID
		}
		return b.handleQuestionCardAction(value, operator), nil
	default:
		return &larkcallback.CardActionTriggerResponse{}, nil
	}
}

func (b *Bridge) claim(messageID string) bool {
	if messageID == "" {
		return true
	}
	now := time.Now().UnixMilli()
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, exists := b.seen[messageID]; exists {
		return false
	}
	b.seen[messageID] = now
	if len(b.seen) > 1000 {
		for id, ts := range b.seen {
			if now-ts > 10*60*1000 {
				delete(b.seen, id)
			}
		}
	}
	return true
}

// engagedTopic reports whether the conversation key already has an engaged fx
// session — in memory this run, or persisted in state. Replies inside such a
// topic continue the conversation without @-mentioning the bot.
func (b *Bridge) engagedTopic(key string) bool {
	if key == "" {
		return false
	}
	if b.lookupConversation(key) != nil {
		return true
	}
	return b.store.Get(key).SessionID != ""
}

func (b *Bridge) handleMessage(msg *feishu.Message) {
	// Feishu reports sender_type "bot" for messages other bots/apps sent into
	// a chat. They are processed like user messages so automations can talk
	// to the assistant — except this bot's own messages, which would loop
	// back into the conversation. Group messages still pass the mention /
	// engaged-topic gating below, same as user senders.
	if msg.SenderType != "" && msg.SenderType != "user" && msg.SenderType != "bot" && msg.SenderType != "app" {
		b.debugf("ignore %s sender message=%s", msg.SenderType, msg.MessageID)
		return
	}
	if (msg.SenderType == "bot" || msg.SenderType == "app") && msg.SenderOpenID != "" && msg.SenderOpenID == b.botOpenID {
		b.debugf("ignore self message=%s", msg.MessageID)
		return
	}
	if !b.claim(msg.MessageID) {
		b.debugf("duplicate message ignored: %s", msg.MessageID)
		return
	}
	key := feishu.ConversationKey(msg)
	if b.effectiveSessionMode(msg.ChatID) == "shared" {
		// Shared session mode: every message of the chat lands in the
		// chat-wide session instead of per-topic sessions.
		if msg.ChatType == "group" {
			key = "group:" + msg.ChatID
		} else if msg.ChatType == "p2p" {
			key = "p2p:" + msg.SenderOpenID
		}
	}
	text, err := feishu.ParseContent(msg, b.botOpenID)
	engaged := b.engagedTopic(key)
	policy := b.effectiveGroupPolicy(msg.ChatID)
	if err != nil {
		if msg.ChatType == "group" {
			mentioned := msg.IsMentioned(b.botOpenID)
			if !mentioned && msg.AddressesOthers(b.botOpenID) {
				b.debugf("group message addressed to others, ignored: %s", msg.MessageID)
				return
			}
			if policy != "open" && !mentioned && !engaged {
				b.debugf("group message ignored (not mentioned): %s", msg.MessageID)
				return
			}
		}
		b.reactReceived(msg.MessageID)
		b.replyText(msg.MessageID, err.Error())
		return
	}
	text = strings.TrimSpace(text)
	cmd := strings.ToLower(text)
	if msg.ChatType == "group" {
		mentioned := msg.IsMentioned(b.botOpenID)
		// A message that @-addresses a concrete member other than us is not
		// for this bot — whoever sent it (a human or another bot simulating
		// a person). It is left alone even in an engaged topic or an open
		// group.
		if !mentioned && msg.AddressesOthers(b.botOpenID) {
			b.debugf("group message addressed to others, ignored: %s", msg.MessageID)
			return
		}
		// Reply mode: the topic override (memory) when set, else the
		// inherited group mode. mention-only answers only @-mentions and
		// slash commands. The effective groupPolicy (adjusted by the group
		// reply mode) still quiets non-engaged conversations.
		mentionOnly, _ := b.topicReplyMentionOnly(key, msg.ChatID)
		if !mentioned && !isSlashCommand(text) {
			if mentionOnly || (policy != "open" && !engaged) {
				b.debugf("group message ignored (mention-only=%v policy=%s engaged=%v): %s", mentionOnly, policy, engaged, msg.MessageID)
				return
			}
		}
	}

	// Messages matching the chat's ignoreMessagePatterns are dropped
	// silently, before the emoji reaction and any session/command handling.
	if b.messageIgnored(msg.ChatID, text) {
		b.debugf("message ignored by ignoreMessagePatterns: %s", msg.MessageID)
		return
	}

	// Acknowledge receipt with one emoji reaction before processing.
	b.reactReceived(msg.MessageID)

	rawPreview := msg.Content
	if len(rawPreview) > 500 {
		rawPreview = rawPreview[:500] + "…"
	}
	b.debugf("message %s key=%s chat=%s type=%s len=%d parent=%s root=%s thread=%s raw=%q",
		msg.MessageID, key, msg.ChatType, msg.MsgType, len(text),
		msg.ParentID, msg.RootID, msg.ThreadID, rawPreview)

	// Immediate commands, handled even while a turn runs.
	if cmd == "/stop" {
		// The /stop may arrive outside the busy topic (a bare message maps to
		// the chat-wide key); cancel this conversation first, then every other
		// conversation of the same chat so the request still reaches a running
		// topic session.
		cancelled := b.cancelPendingForConversation(key, "已停止")
		if conv := b.lookupConversation(key); conv != nil && conv.sess.Cancel() {
			cancelled = true
		}
		stopped := 0
		if cancelled {
			stopped = 1
		}
		stopped += b.stopChatBusy(key, chatPrefix(msg))
		switch {
		case stopped > 1:
			b.replyText(msg.MessageID, fmt.Sprintf("已发送停止请求（%d 个会话）。", stopped))
		case stopped == 1:
			b.replyText(msg.MessageID, "已发送停止请求。")
		default:
			b.replyText(msg.MessageID, "当前没有进行中的处理。")
		}
		return
	}
	if cmd == "/status" {
		b.replyText(msg.MessageID, b.statusText(key, msg.ChatID))
		return
	}
	if cmd == "/help" || cmd == "/commands" {
		b.replyText(msg.MessageID, helpText)
		return
	}
	if cmd == "/reply" || strings.HasPrefix(cmd, "/reply ") {
		arg := strings.TrimSpace(strings.TrimPrefix(strings.ToLower(text), "/reply"))
		b.replyText(msg.MessageID, b.handleReplyCommand(key, msg, arg))
		return
	}
	if cmd == "/mode" || strings.HasPrefix(cmd, "/mode ") {
		arg := strings.TrimSpace(strings.TrimPrefix(strings.ToLower(text), "/mode"))
		b.replyText(msg.MessageID, b.handleModeCommand(msg, arg))
		return
	}
	if cmd == "/queue" || strings.HasPrefix(cmd, "/queue ") {
		arg := strings.TrimSpace(strings.TrimPrefix(strings.ToLower(text), "/queue"))
		b.replyText(msg.MessageID, b.handleQueueCommand(msg, arg))
		return
	}
	if cmd == "/provider" || strings.HasPrefix(cmd, "/provider ") {
		arg := strings.TrimSpace(text[len("/provider"):])
		b.handleProviderCommand(key, msg, arg)
		return
	}
	if cmd == "/model" || strings.HasPrefix(cmd, "/model ") {
		arg := strings.TrimSpace(text[len("/model"):])
		b.handleModelCommand(key, msg, arg)
		return
	}

	// Fill in a caption for attachment-only messages before any steering
	// decision: a steered image must reach fx with a text block.
	if text == "" {
		switch {
		case msg.MsgType == "merge_forward":
			text = "用户发送了一条合并转发消息"
		case len(feishu.ExtractImageKeys(msg)) > 0:
			text = "用户发送了一张图片"
		case len(feishu.ExtractFileRefs(msg)) > 0:
			var names []string
			for _, ref := range feishu.ExtractFileRefs(msg) {
				if name := strings.TrimSpace(ref.FileName); name != "" {
					names = append(names, name)
				}
			}
			if len(names) > 0 {
				text = "用户发送了文件：" + strings.Join(names, "、")
			} else {
				text = "用户发送了文件"
			}
		default:
			// A bare @mention in a group with no text: prompt the agent with a
			// short acknowledgment request rather than dropping the message.
			text = "你好"
		}
	}

	admin := b.cfg.IsAdminForChat(msg.ChatID, msg.SenderOpenID)
	plan := b.planForMessage(msg.ChatID, key, msg.SenderOpenID, admin)

	// A reply inside the topic rooted at the message a busy conversation is
	// currently answering belongs to that running turn — steer it there
	// instead of opening a fresh topic session whose card would start behind
	// the running one. This is the p2p / group topic-mode case: the bot's
	// in-thread reply moves the conversation surface to a topic the running
	// conversation cannot see. Pending questions win over steering, mirroring
	// the in-conversation order.
	if root := msg.RootID; root != "" {
		if busy := b.busyConvReplyingTo(msg.ChatID, root); busy != nil {
			if pending := b.pendingForKey(busy.key); pending != nil && pending.acceptsText() {
				if b.resolvePending(pending, text, false, "", msg.SenderOpenID) {
					return
				}
			}
			if b.steerInto(busy, msg, text, plan) {
				return
			}
		}
	}

	conv := b.getConversation(key, msg.ChatID, plan)
	if cmd == "/new" {
		b.cancelPendingForConversation(key, "已开始新会话")
		b.enqueuePlanChange(conv, plan, msg)
		conv.sess.Cancel()
		if msg.MessageID != "" {
			// /new resets the gap clock so the next turn does not ask about a
			// session that was just reset explicitly.
			b.store.MarkLastMessage(key, msg.MessageID)
		}
		b.enqueue(conv, job{kind: jobReset, msg: msg})
		return
	}
	if strings.HasPrefix(cmd, "/workspace") {
		rest := strings.TrimSpace(text[len("/workspace"):])
		if rest == "" {
			b.replyText(msg.MessageID, "当前工作区："+conv.sess.Status().Workspace+"\n用法：/workspace <目录路径>")
			return
		}
		abs, err := filepath.Abs(rest)
		if err != nil {
			b.replyText(msg.MessageID, "无效路径："+err.Error())
			return
		}
		if info, err := os.Stat(abs); err != nil || !info.IsDir() {
			b.replyText(msg.MessageID, "目录不存在："+abs)
			return
		}
		b.cancelPendingForConversation(key, "已切换工作区")
		b.enqueuePlanChange(conv, plan, msg)
		conv.sess.Cancel()
		b.enqueue(conv, job{kind: jobWorkspace, msg: msg, workspace: abs})
		return
	}

	// A text reply while a question card is pending answers that question
	// instead of starting a new agent turn. It runs in the session that asked,
	// so the sender's capability plan is not switched here. Prompts that are
	// answered by buttons alone (session gap) are skipped: the message then
	// queues behind the prompt like any other input.
	if pending := b.pendingForKey(key); pending != nil && pending.acceptsText() {
		if text == "" {
			return
		}
		if b.resolvePending(pending, text, false, "", msg.SenderOpenID) {
			return
		}
		// The prompt was resolved concurrently (card click racing this
		// message): fall through so the text is not lost.
	}

	// Route the message into the busy conversation according to the chat's
	// queue policy: steer it into the running turn (fx absorbs the new input
	// mid-turn), interrupt the running turn, or queue behind it.
	if conv.sess.Status().Busy {
		// Steering forwards the message into the RUNNING turn, which keeps
		// executing under its own capability plan. That must never hand the
		// sender more privilege than they already hold, so the running plan
		// has to be no wider than the sender's own plan (same
		// restrictionCount comparison as the widening/narrowing decision in
		// applyCapabilities): an admin or a fully granted sender may steer
		// into any turn of the conversation — their text then runs with the
		// running turn's narrower limits — while a plain user steering into
		// a wider, e.g. admin, turn would run beyond their own limits and
		// falls back to queue/interrupt so the plan switch happens between
		// turns. Exact key equality here would also block the common case of
		// an admin replying inside a busy alarm-topic turn. Text, images and
		// files all steer: attachments are fetched like a normal turn's and
		// ride along as ACP blocks.
		runningKey, _ := conv.planKey.Load().(string)
		steerEligible := maySteer(plan, runningKey)
		switch nextTurnAction(b.effectiveQueuePolicy(msg.ChatID), steerEligible, len(conv.jobs) == 0) {
		case "steer":
			conv.addSteered(msg.MessageID)
			if b.steerRunningTurn(conv, msg, text) {
				return
			}
			// No running turn absorbed the input. Steer sends nothing to fx
			// unless a turn is active, so fx will not run the text on its
			// own: drop the marker and fall through to a normal new turn
			// through the queue.
			conv.removeSteered(msg.MessageID)
		case "interrupt":
			if old := conv.replyTarget(); old != "" && old != msg.MessageID {
				b.replyText(old, "已被新消息打断，正在处理最新消息。")
			}
			conv.sess.Cancel()
		default:
			b.replyText(msg.MessageID, fmt.Sprintf("已排队（前面还有 %d 条），当前处理完成后自动继续。", len(conv.jobs)+1))
		}
	}
	b.enqueuePlanChange(conv, plan, msg)
	b.enqueue(conv, job{kind: jobPrompt, msg: msg, text: text})
}

// addSteered records a message id that was steered into the running turn.
func (c *conversation) addSteered(msgID string) {
	c.steeredMu.Lock()
	c.steeredMsgs = append(c.steeredMsgs, msgID)
	c.steeredMu.Unlock()
}

// removeSteered drops a message id from the steered list (the turn ended
// before fx accepted the steer).
func (c *conversation) removeSteered(msgID string) {
	c.steeredMu.Lock()
	kept := c.steeredMsgs[:0]
	for _, id := range c.steeredMsgs {
		if id != msgID {
			kept = append(kept, id)
		}
	}
	c.steeredMsgs = kept
	c.steeredMu.Unlock()
}

// takeSteered drains the steered message ids of the running turn.
func (c *conversation) takeSteered() []string {
	c.steeredMu.Lock()
	ids := c.steeredMsgs
	c.steeredMsgs = nil
	c.steeredMu.Unlock()
	return ids
}

// maySteer reports whether a sender may steer into a turn running under
// runningKey. Steering runs the text under the RUNNING plan, so that plan
// must never be wider than the sender's own. An unrestricted sender — admin
// or fully bypass-granted, restrictionCount 0 — may steer into any turn since
// every plan is no wider than theirs; their text then runs under the running
// turn's limits. Every other sender must match the running plan exactly:
// restrictionCount only counts restriction categories, so two differently
// shaped plans (paths vs domains) compare equal without being equally narrow,
// which would let a plain user steer into a turn whose limits differ from
// their own.
func maySteer(sender capabilityPlan, runningKey string) bool {
	return sender.restrictionCount() == 0 || sender.Key() == runningKey
}

// busyConvReplyingTo finds a conversation of the chat whose worker is
// currently answering rootID — the thread root an incoming reply points at.
// replyTarget spans the whole prompt turn (set at processPrompt entry), so
// this matches turns that are streaming as well as turns still preparing.
func (b *Bridge) busyConvReplyingTo(chatID, rootID string) *conversation {
	if rootID == "" {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, conv := range b.convs {
		if conv.chatID == chatID && conv.replyTarget() == rootID {
			return conv
		}
	}
	return nil
}

// steerInto forwards msg into conv's running turn when the queue policy is
// steer and the privilege rule allows it; it never interrupts or queues —
// those fall back to the message's own conversation via the caller.
func (b *Bridge) steerInto(conv *conversation, msg *feishu.Message, text string, plan capabilityPlan) bool {
	runningKey, _ := conv.planKey.Load().(string)
	if !maySteer(plan, runningKey) {
		return false
	}
	if nextTurnAction(b.effectiveQueuePolicy(conv.chatID), true, len(conv.jobs) == 0) != "steer" {
		return false
	}
	conv.addSteered(msg.MessageID)
	if b.steerRunningTurn(conv, msg, text) {
		return true
	}
	conv.removeSteered(msg.MessageID)
	return false
}

// steerRunningTurn forwards the message into the conversation's running turn
// and surfaces it on the streaming card the user is watching. When the prompt
// is still being prepared (no active fx turn yet) it waits briefly for fx to
// accept steers; images and files are fetched once a turn is actually there
// and ride along as ACP blocks. Returns false when no running turn absorbed
// the input.
func (b *Bridge) steerRunningTurn(conv *conversation, msg *feishu.Message, text string) bool {
	if !b.waitSteerable(conv) {
		return false
	}
	images := b.fetchMessageImages(context.Background(), msg.MessageID, feishu.ExtractImageKeys(msg))
	files := b.fetchMessageFiles(context.Background(), b.conversationWorkspace(conv), msg.MessageID, feishu.ExtractFileRefs(msg))
	if !conv.sess.Steer(text, images, files) {
		// The turn ended while the attachments were being fetched.
		return false
	}
	if rep := conv.activeRep.Load(); rep != nil {
		// The note and caption form a fixed block at the current end of the
		// stream: later agent output lands below it instead of pushing it to
		// the card bottom. Only the receipt heading is sized up (heading-1);
		// the caption stays at body size. Images are not rendered on the card
		// (CardKit rejects img elements here) — the heading names the count.
		heading, caption := steerNote(text, len(images), feishu.ExtractFileRefs(msg))
		rep.InsertBlock(card.Block{
			Note: heading,
			Body: caption,
			Size: "heading-1",
		})
	}
	return true
}

// waitSteerable reports whether a steer target is available now or appears
// within b.steerWait: building the streaming card, assembling the prompt and
// (on a cold session) spawning the fx process all happen before fx marks the
// turn active, and a message arriving in that window belongs to the turn
// whose card the user is already watching — it should land on that card, not
// open a new one.
func (b *Bridge) waitSteerable(conv *conversation) bool {
	if conv.sess.Status().Busy {
		return true
	}
	deadline := time.Now().Add(b.steerWait)
	for time.Now().Before(deadline) {
		// Keep waiting only while a prompt is actually being prepared
		// (replyTarget spans the whole processPrompt); once the worker moves
		// on, the message becomes a new turn.
		if conv.replyTarget() == "" {
			return false
		}
		if conv.sess.Status().Busy {
			return true
		}
		time.Sleep(b.steerPoll)
	}
	return false
}

// steerCaption trims the "[图片]"-style placeholders ParseContent writes for
// media nodes — the real images render as card img elements — and drops the
// boilerplate captions synthesized for attachment-only messages, which would
// only repeat what the receipt line already says.
func steerCaption(text string) string {
	t := strings.ReplaceAll(text, "[图片]", "")
	t = strings.ReplaceAll(t, "[媒体]", "")
	t = strings.TrimSpace(t)
	if t == "" || strings.HasPrefix(t, "用户发送了") || t == "你好" {
		return ""
	}
	return truncateRunes(t, 200)
}

// steerNote renders the card receipt block for a steered message: the heading
// line (rendered with the block's text_size) names the merged attachments, the
// caption quotes the message text at the default body size. Images are not
// embedded here — reply.InsertBlock renders them as width-fit img elements
// right below this note.
func steerNote(text string, imageCount int, fileRefs []feishu.FileRef) (heading, caption string) {
	var extras []string
	if imageCount > 0 {
		extras = append(extras, fmt.Sprintf("图片 %d 张", imageCount))
	}
	if len(fileRefs) > 0 {
		names := make([]string, 0, len(fileRefs))
		for _, ref := range fileRefs {
			names = append(names, truncateRunes(ref.FileName, 60))
		}
		extras = append(extras, "文件 "+strings.Join(names, "、"))
	}
	suffix := ""
	if len(extras) > 0 {
		suffix = "（" + strings.Join(extras, "、") + "）"
	}
	heading = "↩️ 收到新消息" + suffix + "，已并入当前处理"
	caption = steerCaption(text)
	return heading, caption
}

// enqueuePlanChange queues a capability-plan switch when the message sender's
// plan differs from the conversation's current one. The switch runs in the
// serialized worker, so it never interrupts an active turn.
func (b *Bridge) enqueuePlanChange(conv *conversation, plan capabilityPlan, msg *feishu.Message) {
	if cur, _ := conv.planKey.Load().(string); cur == plan.Key() {
		return
	}
	b.enqueue(conv, job{kind: jobCapabilities, msg: msg, plan: plan})
}

func isSlashCommand(text string) bool {
	cmd := strings.ToLower(strings.TrimSpace(text))
	switch cmd {
	case "/new", "/stop", "/status", "/help", "/commands", "/reply", "/mode", "/queue", "/provider", "/model":
		return true
	}
	return strings.HasPrefix(cmd, "/workspace") || strings.HasPrefix(cmd, "/reply ") || strings.HasPrefix(cmd, "/mode ") || strings.HasPrefix(cmd, "/queue ") || strings.HasPrefix(cmd, "/provider ") || strings.HasPrefix(cmd, "/model ")
}

func (b *Bridge) enqueue(conv *conversation, j job) {
	select {
	case conv.jobs <- j:
	default:
		b.replyText(j.msg.MessageID, "消息排队已满，请稍后再试。")
	}
}

// tryEnqueue enqueues without blocking or user feedback; used by the idle
// reaper, which can simply retry on the next tick when the queue is full.
func (b *Bridge) tryEnqueue(conv *conversation, j job) {
	select {
	case conv.jobs <- j:
	default:
	}
}

// idleTimeout returns the configured idle timeout for fx acp sessions; 0
// disables reaping.
func (b *Bridge) idleTimeout() time.Duration {
	if b.cfg == nil {
		return 0
	}
	sec := b.cfg.SessionIdleTimeout()
	if sec <= 0 {
		return 0
	}
	return time.Duration(sec) * time.Second
}

// touchActivity records user-driven activity for the idle reaper.
func (b *Bridge) touchActivity(conv *conversation) {
	b.mu.Lock()
	conv.lastActivity = time.Now()
	b.mu.Unlock()
}

// idleExpired reports whether a conversation idle since last exceeds timeout.
func idleExpired(last, now time.Time, timeout time.Duration) bool {
	if timeout <= 0 {
		return false
	}
	if last.IsZero() {
		last = now
	}
	return now.Sub(last) >= timeout
}

// idleReaper periodically enqueues a reaping check to every conversation; the
// check runs on the conversation's own worker so it never races a running
// turn.
func (b *Bridge) idleReaper(ctx context.Context) {
	timeout := b.idleTimeout()
	tick := timeout / 4
	if tick < 30*time.Second {
		tick = 30 * time.Second
	}
	if tick > time.Minute {
		tick = time.Minute
	}
	ticker := time.NewTicker(tick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			b.mu.Lock()
			convs := make([]*conversation, 0, len(b.convs))
			for _, conv := range b.convs {
				convs = append(convs, conv)
			}
			b.mu.Unlock()
			for _, conv := range convs {
				if conv.sess.ProcActive() {
					b.tryEnqueue(conv, job{kind: jobIdleReap})
				}
			}
		}
	}
}

// reapIfIdle closes the fx acp process of a conversation that has been idle
// longer than sessionIdleTimeoutSec. After reaping, the next message starts a
// fresh fx session; workspace and capability plan are untouched.
func (b *Bridge) reapIfIdle(conv *conversation) {
	timeout := b.idleTimeout()
	if timeout <= 0 {
		return
	}
	b.mu.Lock()
	last := conv.lastActivity
	b.mu.Unlock()
	if !idleExpired(last, time.Now(), timeout) {
		return
	}
	st := conv.sess.Status()
	if st.Busy {
		// A running turn is not idle; the next tick rechecks after it ends.
		return
	}
	if !conv.sess.ProcActive() {
		return
	}
	b.logger.Printf("session idle over %s, closing fx acp: %s", timeout, conv.key)
	conv.sess.Reset(b.rootCtx)
}

func (b *Bridge) lookupConversation(key string) *conversation {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.convs[key]
}

// getConversation returns the conversation for key, creating it (and its
// worker) with the message's capability plan when missing.
func (b *Bridge) getConversation(key, chatID string, plan capabilityPlan) *conversation {
	b.mu.Lock()
	defer b.mu.Unlock()
	if conv, ok := b.convs[key]; ok {
		return conv
	}
	workspace := b.cfg.Workspace
	if saved := b.store.Get(key); saved.Workspace != "" {
		workspace = saved.Workspace
	}
	keyForLog := key
	logf := func(format string, args ...any) {
		b.logger.Printf("[%s] "+format, append([]any{keyForLog}, args...)...)
	}
	debugf := func(format string, args ...any) {
		if b.cfg.Debug {
			b.logger.Printf("debug [%s] "+format, append([]any{keyForLog}, args...)...)
		}
	}
	sess := b.newSession(key, chatID, plan, workspace, logf, debugf)
	conv := &conversation{
		key:          key,
		chatID:       chatID,
		sess:         sess,
		jobs:         make(chan job, 16),
		lastActivity: time.Now(),
	}
	conv.planKey.Store(plan.Key())
	conv.oldCount.Store(int64(plan.restrictionCount()))
	isAdmin := plan.Key() == b.adminPlan.Key()
	conv.admin.Store(isAdmin)
	conv.feishuMCP.Store(plan.mcpFilter.Allows("feishu"))
	if url, token := b.registerBridgeMCP(key); url != "" {
		sess.MCPURL = url
		conv.mcpToken = token
	} else {
		b.logger.Printf("[%s] question MCP server unavailable", key)
	}
	b.convs[key] = conv
	b.wg.Add(1)
	go b.runWorker(conv)
	return conv
}

// planForSender returns the capability plan for a message sender: admins get
// the unrestricted plan, everyone else the per-chat plan.
func (b *Bridge) planForSender(chatID string, admin bool) capabilityPlan {
	if admin {
		return b.adminPlan
	}
	return b.planForChat(chatID)
}

// planForMessage computes the capability plan for one message: admins get the
// unrestricted plan; other senders get the per-chat plan relaxed by every
// bypass grant (persisted group grants or in-memory topic grants) that covers
// them.
func (b *Bridge) planForMessage(chatID, convKey, sender string, admin bool) capabilityPlan {
	if admin {
		return b.adminPlan
	}
	plan := b.planForChat(chatID)
	for _, grant := range b.bypass.GrantsFor(chatID, sender) {
		plan = applyGrant(plan, grant.Type)
	}
	for _, grant := range b.topicGrantsFor(convKey, sender) {
		plan = applyGrant(plan, grant.Type)
	}
	return plan
}

// applyGrant relaxes one restriction type on the plan. Unknown types are
// ignored.
func applyGrant(plan capabilityPlan, typ string) capabilityPlan {
	switch bypass.NormalizeType(typ) {
	case bypass.TypeAll:
		plan.skillsFilter = caps.Parse("all")
		plan.allowedCommands, plan.deniedCommands = nil, nil
		plan.allowedTools, plan.deniedTools = nil, nil
		plan.allowedPaths, plan.deniedPaths, plan.writePaths = nil, nil, nil
		plan.allowedDomains, plan.deniedDomains = nil, nil
	case bypass.TypeSkills:
		plan.skillsFilter = caps.Parse("all")
	case bypass.TypeTools:
		plan.allowedTools, plan.deniedTools = nil, nil
	case bypass.TypePaths:
		plan.allowedPaths, plan.deniedPaths, plan.writePaths = nil, nil, nil
	case bypass.TypeDomains:
		plan.allowedDomains, plan.deniedDomains = nil, nil
	case bypass.TypeCommands:
		plan.allowedCommands, plan.deniedCommands = nil, nil
	}
	return plan
}

// restrictionCount counts the restriction categories a plan enforces; a lower
// count means a more permissive plan.
func (p capabilityPlan) restrictionCount() int {
	n := 0
	if !p.skillsFilter.IsAll() {
		n++
	}
	for _, list := range [][]string{
		p.allowedCommands, p.deniedCommands,
		p.allowedTools, p.deniedTools,
		p.allowedPaths, p.deniedPaths, p.writePaths,
		p.allowedDomains, p.deniedDomains,
	} {
		if len(list) > 0 {
			n++
		}
	}
	return n
}

// Key renders the plan as one comparable string.
func (p capabilityPlan) Key() string {
	parts := []string{
		"mcp=" + p.mcpFilter.String(),
		"skills=" + p.skillsFilter.String(),
		fmt.Sprintf("profileAll=%v servers=%d", p.profileMCP.UseProfileAll, len(p.profileMCP.Servers)),
		"ac=" + strings.Join(p.allowedCommands, ","),
		"dc=" + strings.Join(p.deniedCommands, ","),
		"at=" + strings.Join(p.allowedTools, ","),
		"dt=" + strings.Join(p.deniedTools, ","),
		"ap=" + strings.Join(p.allowedPaths, ","),
		"dp=" + strings.Join(p.deniedPaths, ","),
		"wp=" + strings.Join(p.writePaths, ","),
		"ad=" + strings.Join(p.allowedDomains, ","),
		"dd=" + strings.Join(p.deniedDomains, ","),
	}
	return strings.Join(parts, "|")
}

// setCurrentSender records the open_id of the message being processed.
func (c *conversation) setCurrentSender(openID string) { c.sender.Store(openID) }

// currentSender returns the open_id of the message being processed, or "".
func (c *conversation) currentSender() string {
	if v, ok := c.sender.Load().(string); ok {
		return v
	}
	return ""
}

// newSession builds an fx session for one capability plan. The skills filter
// and policy lists reach the fx PreToolUse hook through the process
// environment, so a plan change requires a new fx acp process.
func (b *Bridge) newSession(key, chatID string, plan capabilityPlan, workspace string, logf, debugf func(string, ...any)) *fxsession.Session {
	sess := fxsession.New(key, workspace, b.cfg.FXBin, b.cfg.PermissionModeForChat(chatID), b.store, logf, debugf)
	sess.AppName = b.cfg.AppName
	sess.SetPreferredProvider(b.effectiveDefaultProvider(chatID))
	sess.SetPreferredModel(b.effectiveDefaultModel(chatID))
	sess.ProfileMCPServers = plan.profileMCP.UseProfileAll
	sess.ExtraMCPServers = plan.profileMCP.Servers
	sess.SystemPrompt = b.cfg.SystemPromptForChat(chatID)
	if !plan.skillsFilter.IsAll() {
		sess.ExtraEnv = append(sess.ExtraEnv, skillhook.EnvFilter+"="+plan.skillsFilter.String())
	}
	sess.ExtraEnv = append(sess.ExtraEnv, plan.policy().Env()...)
	return sess
}

// registerBridgeMCP attaches a fresh loopback MCP endpoint (ask_user,
// request_bypass and set_reply_mode) for one conversation key. It returns the
// endpoint URL and its token. The endpoint is attached for every plan so
// request_bypass and set_reply_mode stay reachable even in mcp=none chats;
// ask_user itself is gated by feishuMCP.
func (b *Bridge) registerBridgeMCP(key string) (string, string) {
	qSrv, err := b.ensureQuestionServer()
	if err != nil {
		return "", ""
	}
	token := mcphttp.RandomToken()
	qSrv.Register(token, func(ctx context.Context, name string, args json.RawMessage) (string, error) {
		switch name {
		case "request_bypass":
			return b.handleBypassRequest(ctx, key, args)
		case "set_reply_mode":
			return b.handleSetReplyMode(ctx, key, args)
		default:
			return b.handleAskTool(ctx, key, args)
		}
	})
	return qSrv.URL(token), token
}

// handleSetReplyMode is the MCP set_reply_mode tool: the agent toggles how a
// conversation answers. scope=topic (default) switches the current topic in
// memory; scope=group switches the whole group — persisted next to the state
// file and adjusting the chat's effective groupPolicy — and topics inherit it.
func (b *Bridge) handleSetReplyMode(ctx context.Context, key string, rawArgs json.RawMessage) (string, error) {
	_ = ctx
	var args struct {
		Mode  string `json:"mode"`
		Scope string `json:"scope"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return "", fmt.Errorf("解析参数失败: %w", err)
	}
	mode := strings.ToLower(strings.TrimSpace(args.Mode))
	scope := strings.ToLower(strings.TrimSpace(args.Scope))
	if scope == "" {
		scope = "topic"
	}
	if scope != "topic" && scope != "group" {
		return "", fmt.Errorf(`scope 必须是 "topic"（当前话题，内存内有效）或 "group"（整个群，持久化并调整 groupPolicy）`)
	}
	if mode != "always" && mode != "mention" && mode != "default" {
		return "", fmt.Errorf("mode 必须是 always（回复所有消息）、mention（仅 @ 我才回复）或 default（跟随群级/配置）")
	}
	conv := b.lookupConversation(key)
	if conv == nil {
		return "", fmt.Errorf("conversation not found")
	}
	if strings.HasPrefix(key, "p2p:") {
		return "", fmt.Errorf("单聊会话始终回复所有消息，不支持切换回复模式")
	}
	if scope == "group" {
		return b.setGroupReplyMode(key, conv.chatID, conv.currentSender(), mode)
	}
	// Topic scope: in-memory override for this conversation.
	mentionOnly := mode == "mention"
	b.mu.Lock()
	if mode == "default" {
		delete(b.topicReplyModes, key)
	} else {
		b.topicReplyModes[key] = mentionOnly
	}
	b.mu.Unlock()
	if mode == "mention" {
		return "已切换：当前话题内仅 @ 我才回复（内存内有效，重启或恢复默认后继承群级模式）。请告知用户已生效。", nil
	}
	if mode == "always" {
		return "已恢复：当前话题内所有消息都会回复（覆盖群级模式）。", nil
	}
	return "已清除话题覆盖：当前话题继承群级回复模式。", nil
}

// setGroupReplyMode applies the group-level reply mode: it persists the
// override and adjusts the chat's effective groupPolicy (mention/always map
// to mention/open). Group scope is admin-only.
func (b *Bridge) setGroupReplyMode(key, chatID, sender, mode string) (string, error) {
	if sender == "" {
		return "", fmt.Errorf("无法确定发送者身份")
	}
	if !b.cfg.IsAdminForChat(chatID, sender) {
		return "", fmt.Errorf("仅管理员可调整群级回复模式")
	}
	var replyText string
	switch mode {
	case "mention":
		if err := b.replyModes.Set(chatID, true); err != nil {
			return "", fmt.Errorf("保存群级回复模式失败: %w", err)
		}
		replyText = "群级回复模式已切换：整个群仅 @ 我才回复（groupPolicy 调整为 mention），所有话题默认继承；重启后仍生效。当前话题也已随之安静。"
	case "always":
		if err := b.replyModes.Set(chatID, false); err != nil {
			return "", fmt.Errorf("保存群级回复模式失败: %w", err)
		}
		replyText = "群级回复模式已切换：整个群回复所有消息（groupPolicy 调整为 open），所有话题默认继承；重启后仍生效。"
	case "default":
		if err := b.replyModes.Clear(chatID); err != nil {
			return "", fmt.Errorf("清除群级回复模式失败: %w", err)
		}
		replyText = "群级覆盖已清除：该群跟随配置中的 groupPolicy。"
	}
	b.mu.Lock()
	delete(b.topicReplyModes, key)
	b.mu.Unlock()
	return replyText, nil
}

// handleReplyCommand implements the /reply slash command. In a topic it
// switches the topic mode (memory); /reply group ... switches the whole group
// (persisted, admin-only); /reply shows the current modes.
func (b *Bridge) handleReplyCommand(key string, msg *feishu.Message, arg string) string {
	if msg.ChatType != "group" {
		return "/reply 仅群聊会话支持；单聊始终回复所有消息。"
	}
	fields := strings.Fields(strings.ToLower(arg))
	rest := strings.Join(fields, " ")
	if rest == "group" || strings.HasPrefix(rest, "group ") {
		if msg.SenderOpenID == "" || !b.cfg.IsAdminForChat(msg.ChatID, msg.SenderOpenID) {
			return "仅管理员可调整群级回复模式。"
		}
		mode := strings.TrimSpace(strings.TrimPrefix(rest, "group"))
		switch mode {
		case "mention", "always", "default":
			if res, err := b.setGroupReplyMode(key, msg.ChatID, msg.SenderOpenID, mode); err != nil {
				return err.Error()
			} else {
				return res
			}
		case "":
			if mentionOnly, set := b.groupReplyMentionOnly(msg.ChatID); set {
				if mentionOnly {
					return "群级回复模式：仅 @ 我才回复（/reply group always 恢复；/reply group default 跟随配置）。"
				}
				return "群级回复模式：回复所有消息（/reply group mention 收紧；/reply group default 跟随配置）。"
			}
			return "群级回复模式：跟随配置中的 groupPolicy（/reply group mention|always|default 调整）。"
		default:
			return "用法：/reply group [always|mention|default]"
		}
	}
	isTopic := strings.Contains(key, ":thread:")
	switch rest {
	case "always", "mention", "default":
		if !isTopic {
			return "当前会话不是话题：请用 /reply group [always|mention|default] 调整群级模式。"
		}
		// Topic scope is in-memory and needs no active fx session, so /reply
		// works as the very first command of a fresh topic.
		b.mu.Lock()
		switch rest {
		case "mention":
			b.topicReplyModes[key] = true
		default:
			delete(b.topicReplyModes, key)
		}
		b.mu.Unlock()
		if rest == "mention" {
			return "已切换：当前话题内仅 @ 我才回复（内存内有效，恢复默认后继承群级模式）。"
		}
		if rest == "always" {
			return "已恢复：当前话题内所有消息都会回复（覆盖群级模式）。"
		}
		return "已清除话题覆盖：当前话题继承群级回复模式。"
	case "":
		mentionOnly, _ := b.topicReplyMentionOnly(key, msg.ChatID)
		if mentionOnly {
			return "当前话题回复模式：仅 @ 我才回复（/reply always 恢复；/reply group ... 调整群级）。"
		}
		return "当前话题回复模式：回复所有消息（/reply mention 切换为仅 @ 响应；/reply group ... 调整群级）。"
	default:
		return "用法：/reply [always|mention|default]（当前话题）；/reply group [always|mention|default]（整个群，管理员）。"
	}
}

// handleModeCommand switches the chat session mode: topic (default, each @
// opens its own topic session) or shared (one chat-wide session, /new
// resets). Works for groups (admin-only, persisted in replymodes.toml like
// the /reply group mode) and p2p chats (the peer may switch freely).
func (b *Bridge) handleModeCommand(msg *feishu.Message, arg string) string {
	switch arg {
	case "":
		if b.effectiveSessionMode(msg.ChatID) == "shared" {
			if msg.ChatType == "p2p" {
				return "当前会话模式：共享会话（单聊所有消息共享一个会话，/new 重置；/mode topic 恢复 @ 创建话题）。"
			}
			return "当前会话模式：共享会话（整群一个会话，/new 重置；/mode topic 切回话题模式）。"
		}
		if msg.ChatType == "p2p" {
			return "当前会话模式：话题（@ 创建新话题会话，普通消息走共享会话；/mode shared 切换为全部共享）。"
		}
		return "当前会话模式：话题（每次 @ 创建新话题会话；/mode shared 切换为整群共享会话）。"
	case "topic", "shared":
		if msg.ChatType == "group" && !b.cfg.IsAdminForChat(msg.ChatID, msg.SenderOpenID) {
			return "仅管理员可切换群会话模式。"
		}
		if err := b.replyModes.SetSessionMode(msg.ChatID, arg); err != nil {
			return "保存会话模式失败：" + err.Error()
		}
		if arg == "shared" {
			return "已切换：共享会话模式（所有消息共享一个会话，/new 重置；间隔超过阈值的新消息会先询问是否开启新会话；/mode topic 切回）。"
		}
		return "已切换：话题模式（@ 创建新话题会话，普通消息走共享会话；/mode shared 切换为全部共享）。"
	default:
		return "用法：/mode [topic|shared]。topic=@ 创建新话题会话（默认）；shared=所有消息共享一个会话（/new 重置，间隔超过 sessionGapAskSec 的新消息按 sessionGapAutoReset 自动开新会话或先询问）。"
	}
}

// handleQueueCommand switches how a busy conversation handles new messages:
// steer (forward into the running turn), interrupt (cancel it) or queue (wait
// behind it). Groups require an admin; p2p peers may switch freely.
// Persisted in replymodes.toml like the /mode command.
func (b *Bridge) handleQueueCommand(msg *feishu.Message, arg string) string {
	switch arg {
	case "":
		switch b.effectiveQueuePolicy(msg.ChatID) {
		case "steer":
			return "当前队列策略：steer（忙时新消息转发给运行中的回合；/queue wait|interrupt 切换）。"
		case "interrupt":
			return "当前队列策略：interrupt（忙时新消息打断当前处理；/queue wait|steer 切换）。"
		}
		return "当前队列策略：wait（忙时排队等待，处理完自动继续；/queue steer|interrupt 切换）。"
	case "wait", "steer", "interrupt":
		if msg.ChatType == "group" && !b.cfg.IsAdminForChat(msg.ChatID, msg.SenderOpenID) {
			return "仅管理员可切换群队列策略。"
		}
		if err := b.replyModes.SetQueuePolicy(msg.ChatID, arg); err != nil {
			return "保存队列策略失败：" + err.Error()
		}
		return "已切换队列策略：" + arg + "。"
	default:
		return "用法：/queue [wait|steer|interrupt]。steer=忙时新消息转发给运行中的回合（默认）；interrupt=忙时打断当前处理；wait=忙时排队等待。"
	}
}

func (b *Bridge) runWorker(conv *conversation) {
	defer b.wg.Done()
	defer conv.sess.Close()
	for {
		select {
		case <-b.rootCtx.Done():
			return
		case j := <-conv.jobs:
			switch j.kind {
			case jobPrompt:
				b.touchActivity(conv)
				b.processPrompt(b.rootCtx, conv, j.msg, j.text)
			case jobReset:
				b.touchActivity(conv)
				// /new is a full reset: fall back to the configured global
				// workspace, so changing workspace in config.toml applies to
				// existing conversations with /new instead of being pinned to
				// the saved per-conversation workspace forever.
				if err := b.resetConversationSession(conv); err != nil {
					b.replyText(j.msg.MessageID, "已结束旧会话，但新建 fx 会话失败："+err.Error())
					break
				}
				st := conv.sess.Status()
				if st.SessionID != "" {
					reply := fmt.Sprintf("已开始新会话。\n会话 ID: %s\n工作区: %s", st.SessionID, st.Workspace)
					if st.Provider != "" {
						model := st.Provider
						if st.Model != "" {
							model = st.Provider + "/" + st.Model
						}
						reply += "\n模型: " + model
					}
					if hint := b.topicHint(j.msg); hint != "" {
						reply += "\n" + hint
					}
					b.replyTextAuto(b.rootCtx, j.msg, reply)
				} else {
					b.replyText(j.msg.MessageID, "已开始新会话。")
				}
			case jobWorkspace:
				b.touchActivity(conv)
				conv.sess.Reset(b.rootCtx)
				conv.sess.SetWorkspace(j.workspace)
				reply := fmt.Sprintf("已切换工作区：%s\n下一条消息将使用新工作区并创建新会话。", j.workspace)
				if hint := b.topicHint(j.msg); hint != "" {
					reply += "\n" + hint
				}
				b.replyTextAuto(b.rootCtx, j.msg, reply)
			case jobCapabilities:
				b.touchActivity(conv)
				b.applyCapabilities(conv, j.plan)
			case jobConfig:
				b.applyConfigSwitch(conv, j.msg, j.configID, j.value)
			case jobIdleReap:
				b.reapIfIdle(conv)
			}
		}
	}
}

// topicHint returns a reminder appended to bot replies when the user message
// is a bare top-level mention (no thread/root/parent): the bot creates a topic
// with its reply, and replying inside that topic keeps the context while
// another bare mention starts a fresh session. In p2p chats only an explicit
// @-mention creates a topic; plain messages keep the shared session and get
// no hint. Shared session mode never creates topics, so no hint either.
// In-thread replies already carry their topic.
func (b *Bridge) topicHint(msg *feishu.Message) string {
	if msg == nil {
		return ""
	}
	if msg.ThreadID != "" || msg.RootID != "" || msg.ParentID != "" {
		return ""
	}
	if msg.ChatType == "p2p" && len(msg.Mentions) == 0 {
		return ""
	}
	if b.effectiveSessionMode(msg.ChatID) == "shared" {
		return ""
	}
	return "💡 已为本次对话创建话题：在该话题内引用/回复即可继续（无需 @），上下文会延续；直接再次 @ 机器人会创建新话题（全新会话）。"
}

// applyCapabilities switches a conversation's fx process to the message
// sender's capability plan. Widening the plan (a bypass grant or admin
// takeover) restarts the process but keeps the fx session context; narrowing
// it also resets the context so unrestricted-session content cannot leak into
// a restricted session.
func (b *Bridge) applyCapabilities(conv *conversation, plan capabilityPlan) {
	current, _ := conv.planKey.Load().(string)
	if current == plan.Key() {
		return
	}
	oldCount, _ := conv.oldCount.Load().(int64)
	widening := plan.restrictionCount() <= int(oldCount)
	env := plan.policy().Env()
	if !plan.skillsFilter.IsAll() {
		env = append([]string{skillhook.EnvFilter + "=" + plan.skillsFilter.String()}, env...)
	}
	oldToken := conv.mcpToken
	mcpURL := ""
	if url, token := b.registerBridgeMCP(conv.key); url != "" {
		mcpURL = url
		conv.mcpToken = token
	} else {
		conv.mcpToken = ""
	}
	conv.sess.Reconfigure(
		plan.profileMCP.UseProfileAll,
		plan.profileMCP.Servers,
		b.cfg.SystemPromptForChat(conv.chatID),
		mcpURL,
		env,
		!widening,
	)
	if oldToken != "" && oldToken != conv.mcpToken {
		b.qMu.Lock()
		if b.qServer != nil {
			b.qServer.Unregister(oldToken)
		}
		b.qMu.Unlock()
	}
	conv.planKey.Store(plan.Key())
	conv.oldCount.Store(int64(plan.restrictionCount()))
	conv.admin.Store(plan.Key() == b.adminPlan.Key())
	conv.feishuMCP.Store(plan.mcpFilter.Allows("feishu"))
	b.logger.Printf("[%s] capabilities switched: admin=%v mcp=%s skills=%s resetSession=%v",
		conv.key, conv.admin.Load(), plan.mcpFilter.String(), plan.skillsFilter.String(), !widening)
}

// replyInThread reports whether the bot's reply should ask Feishu to create a
// topic (reply_in_thread=true). Qualifying messages: bare top-level group
// mentions (normal groups), and bare p2p messages that actively @-mention the
// bot — both open their own topic session. Plain p2p messages keep the shared
// session, in-thread replies already carry their topic, and topic-form groups
// make every message a topic by itself.
func (b *Bridge) replyInThread(ctx context.Context, msg *feishu.Message) bool {
	if msg == nil {
		return false
	}
	if msg.ThreadID != "" || msg.RootID != "" || msg.ParentID != "" {
		return false
	}
	if msg.ChatType == "p2p" {
		if b.effectiveSessionMode(msg.ChatID) == "shared" {
			// Shared session mode: plain replies, no topic creation.
			return false
		}
		return len(msg.Mentions) > 0
	}
	if msg.ChatType != "group" {
		return false
	}
	if b.effectiveSessionMode(msg.ChatID) == "shared" {
		// Shared session mode: plain replies, no topic creation.
		return false
	}
	if info := b.cachedChatInfo(ctx, msg.ChatID); info != nil {
		if info.ChatMode == "topic" || info.GroupMessageType == "thread" {
			return false
		}
	}
	return true
}

// cachedChatInfo returns the cached chat metadata, fetching it once per chat.
func (b *Bridge) cachedChatInfo(ctx context.Context, chatID string) *feishu.ChatInfo {
	b.chatMu.Lock()
	info, ok := b.chatCache[chatID]
	b.chatMu.Unlock()
	if ok {
		return &info
	}
	if b.feishu == nil || chatID == "" {
		return nil
	}
	fetchCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	fetched, err := b.feishu.GetChat(fetchCtx, chatID)
	cancel()
	if err != nil {
		b.debugf("fetch chat %s failed: %v", chatID, err)
		return nil
	}
	b.chatMu.Lock()
	b.chatCache[chatID] = *fetched
	b.chatMu.Unlock()
	return fetched
}

// replyTextAuto replies to the message; for bare top-level group mentions it
// creates a topic with the reply (falling back to a plain reply when the chat
// does not support topics).
func (b *Bridge) replyTextAuto(ctx context.Context, msg *feishu.Message, text string) {
	content, _ := json.Marshal(map[string]string{"text": text})
	if b.replyInThread(ctx, msg) {
		if _, err := b.feishu.ReplyInThread(ctx, msg.MessageID, "text", string(content)); err == nil {
			return
		}
	}
	b.replyText(msg.MessageID, text)
}

// sessionGapExceeded reports whether a turn follows a gap longer than the
// configured sessionGapAskSec on a chat-wide shared session — p2p plain
// message sessions and group shared mode. Topic sessions are isolated and
// never trigger it.
func (b *Bridge) sessionGapExceeded(conv *conversation, msg *feishu.Message) bool {
	if msg == nil || strings.Contains(conv.key, ":thread:") {
		return false
	}
	shared := msg.ChatType == "p2p" ||
		(msg.ChatType == "group" && b.effectiveSessionMode(msg.ChatID) == "shared")
	if !shared {
		return false
	}
	gapSec := b.cfg.SessionGapAskSecForChat(msg.ChatID)
	if gapSec <= 0 {
		return false
	}
	saved := b.store.Get(conv.key)
	if saved.LastMsgAt == 0 {
		return false
	}
	return time.Since(time.UnixMilli(saved.LastMsgAt)) > time.Duration(gapSec)*time.Second
}

// gapHumanized renders a gap threshold in seconds for user-visible text.
func gapHumanized(sec int) string {
	if sec >= 60 && sec%60 == 0 {
		return fmt.Sprintf("%d 分钟", sec/60)
	}
	return fmt.Sprintf("%d 秒", sec)
}

// askSessionGap renders an ask_user card asking whether to start a new fx
// session, returning the user's choice; timeouts and cancellations keep the
// current session.
func (b *Bridge) askSessionGap(ctx context.Context, conv *conversation, msg *feishu.Message) bool {
	replyTo := conv.replyTarget()
	if replyTo == "" {
		return false
	}
	question := ask.Question{
		Header:   "新会话",
		Question: fmt.Sprintf("距离上一条消息已超过 %s，是否开启新会话？", gapHumanized(b.cfg.SessionGapAskSecForChat(msg.ChatID))),
		Options: []ask.Option{
			{Label: "开启新会话", Description: "清空上下文后处理本条消息"},
			{Label: "继续当前会话", Description: "沿用现有上下文"},
		},
	}
	answer, cancelled, err := b.askQuestionCard(ctx, pendingKindGap, conv.key, replyTo, question, 0, 1)
	if err != nil {
		b.logger.Printf("[%s] session gap prompt failed: %v", conv.key, err)
		return false
	}
	if cancelled {
		return false
	}
	return strings.Contains(answer, "开启新会话")
}

// resetConversationSession restarts the conversation's fx session with /new
// semantics (workspace falls back to the configured global workspace).
func (b *Bridge) resetConversationSession(conv *conversation) error {
	if b.cfg.Workspace != "" {
		conv.sess.SetWorkspace(b.cfg.Workspace)
	}
	conv.sess.Reset(b.rootCtx)
	ctx, cancel := context.WithTimeout(b.rootCtx, 90*time.Second)
	err := conv.sess.Connect(ctx)
	cancel()
	if err == nil {
		b.dropChatModelUnsupported(conv)
	}
	return err
}

// dropChatModelUnsupported clears the chat-level model choice when the fresh
// fx session dropped it: the settled provider does not offer that model, so
// keeping it would only surface as an HTTP 400 Unknown Model at prompt time
// on every following /new. App-level choices stay: their validity is per chat
// (each chat may run its own provider), and the session drops them per run.
func (b *Bridge) dropChatModelUnsupported(conv *conversation) {
	choice, ok := b.chatModel(conv.chatID)
	if !ok || conv.sess.PreferredModel() != "" {
		return
	}
	if err := b.replyModes.ClearModel(conv.chatID); err != nil {
		b.logger.Printf("[%s] clear unsupported chat model %q: %v", conv.key, choice, err)
		return
	}
	b.logger.Printf("[%s] dropped chat model %q: not offered by the session's provider", conv.key, choice)
}

func (b *Bridge) processPrompt(ctx context.Context, conv *conversation, msg *feishu.Message, text string) {
	conv.setCurrentSender(msg.SenderOpenID)
	defer conv.setCurrentSender("")
	conv.setReplyTarget(msg.MessageID)
	defer conv.setReplyTarget("")
	defer b.cancelPendingForConversation(conv.key, "已结束")

	// A shared-session turn after a long gap starts a fresh fx session —
	// automatically when sessionGapAutoReset is set, otherwise after the
	// user confirms via the ask_user card — so unrelated follow-ups do not
	// silently inherit stale context.
	autoResetNote := ""
	if b.sessionGapExceeded(conv, msg) {
		if b.cfg.SessionGapAutoResetForChat(msg.ChatID) {
			if err := b.resetConversationSession(conv); err != nil {
				b.logger.Printf("[%s] auto-reset fx session after gap failed: %v", conv.key, err)
			} else {
				autoResetNote = fmt.Sprintf("\n\n🔄 已自动开启新会话（距上一条消息超过 %s）。", gapHumanized(b.cfg.SessionGapAskSecForChat(msg.ChatID)))
			}
		} else if b.askSessionGap(ctx, conv, msg) {
			if err := b.resetConversationSession(conv); err != nil {
				b.logger.Printf("[%s] reset fx session after gap prompt failed: %v", conv.key, err)
			}
		}
	}

	runID := fmt.Sprintf("%d", time.Now().UnixNano())
	rep := reply.New(b.feishu, msg.MessageID, conv.key, runID, b.cfg.StreamingEnabled(), b.replyInThread(ctx, msg), b.logger.Printf)
	rep.Start(ctx)
	conv.activeRep.Store(rep)
	// Steered messages are answered here (and the streaming card cleared) when
	// this turn ends, whatever the outcome.
	turnOutcome := ""
	defer func() {
		conv.activeRep.Store(nil)
		steered := conv.takeSteered()
		for _, id := range steered {
			if turnOutcome == "ok" {
				// A ✅ reaction marks the steered message as processed; the
				// result lives in the reply above.
				b.reactMessage(id, "DONE")
			} else {
				b.replyText(id, "本轮处理已结束，这条转达的消息可能未完成，需要时请重新发送。")
			}
		}
	}()

	workspace := b.conversationWorkspace(conv)
	promptText, att := b.buildPrompt(ctx, workspace, msg, text)
	promptText, att, injectedRootID := b.injectTopicRoot(ctx, conv, msg, promptText, att)
	promptText, att = b.injectMissedTopicMessages(ctx, conv, msg, promptText, att)
	if meta := b.messageContextBlock(ctx, msg, injectedRootID); meta != "" {
		promptText = meta + "\n\n" + promptText
	}
	result, err := conv.sess.Prompt(ctx, promptText, att.images, att.files, rep.Append)
	if err == nil {
		rootID := injectedRootID
		if rootID == "" && strings.Contains(conv.key, ":thread:") && msg.MessageID != "" &&
			msg.RootID == "" && msg.ThreadID == "" && msg.ParentID == "" &&
			strings.HasSuffix(conv.key, ":"+msg.MessageID) {
			// The top-level mention was processed in its own topic session;
			// remember it as the root so replies do not inject it again.
			rootID = msg.MessageID
		}
		if rootID != "" {
			if err := b.store.MarkTopicRoot(conv.key, rootID); err != nil {
				b.logger.Printf("[%s] mark topic root %s failed: %v", conv.key, rootID, err)
			}
		}
		// Advance the missed-context catch-up window / gap watermark.
		if msg.MessageID != "" {
			if err := b.store.MarkLastMessage(conv.key, msg.MessageID); err != nil {
				b.logger.Printf("[%s] mark last message %s failed: %v", conv.key, msg.MessageID, err)
			}
		}
	}
	finishCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err != nil {
		if ctx.Err() != nil {
			turnOutcome = "stopped"
			rep.Finish(finishCtx, "", card.StatusStopped, "")
			return
		}
		turnOutcome = "failed"
		b.logger.Printf("[%s] prompt failed: %v", conv.key, err)
		rep.Finish(finishCtx, "", card.StatusFailed, err.Error())
		return
	}
	switch result.StopReason {
	case "cancelled":
		turnOutcome = "stopped"
		rep.Finish(finishCtx, "", card.StatusStopped, "")
	case "end_turn", "max_tokens", "":
		turnOutcome = "ok"
		if hint := b.topicHint(msg); hint != "" {
			rep.Append("\n\n" + hint)
		}
		if autoResetNote != "" {
			rep.Append(autoResetNote)
		}
		rep.Finish(finishCtx, "", card.StatusDone, "")
	default:
		turnOutcome = "failed"
		rep.Finish(finishCtx, "", card.StatusFailed, "停止原因: "+result.StopReason)
	}
}

// injectTopicRoot adds the topic root message to the first prompt of a topic
// session. In topic-form groups Feishu sends the root message event without
// thread_id/root_id/parent_id (so it lands in the group session), and only
// replies carry the root id; without this the topic session lacks its root.
func (b *Bridge) injectTopicRoot(ctx context.Context, conv *conversation, msg *feishu.Message, promptText string, att promptAttachments) (string, promptAttachments, string) {
	if !strings.Contains(conv.key, ":thread:") {
		return promptText, att, ""
	}
	rootID := b.resolveTopicRootID(ctx, msg)
	if rootID == "" {
		return promptText, att, ""
	}
	saved := b.store.Get(conv.key)
	if saved.TopicRootID == rootID {
		b.debugf("topic root %s already injected key=%s", rootID, conv.key)
		return promptText, att, ""
	}
	fetchCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	info, err := b.feishu.GetMessage(fetchCtx, rootID)
	cancel()
	if err != nil {
		b.debugf("fetch topic root message %s failed: %v", rootID, err)
		return promptText, att, ""
	}
	if info.MessageID == "" {
		info.MessageID = rootID
	}
	rendered, rootAtt := b.expandQuotedMessage(ctx, b.conversationWorkspace(conv), info)
	if rendered == "" && len(rootAtt.images) == 0 && len(rootAtt.files) == 0 {
		return promptText, att, ""
	}
	if rendered == "" {
		if len(rootAtt.files) > 0 {
			rendered = "用户发送了文件"
		} else {
			rendered = "用户发送了一张图片"
		}
	}
	b.logger.Printf("[%s] inject topic root message %s type=%s text_len=%d images=%d files=%d", conv.key, rootID, info.MsgType, len(rendered), len(rootAtt.images), len(rootAtt.files))
	b.debugf("injected topic root key=%s root=%s type=%s text=%q", conv.key, rootID, info.MsgType, rendered)
	return "[话题根消息]\n" + rendered + "\n\n" + promptText, att.prepend(rootAtt), rootID
}

const (
	maxMissedTopicMessages = 20
	maxMissedTopicChars    = 6000
)

// injectMissedTopicMessages prepends the topic messages produced after the
// last processed message (mention-only chatter, notifications) so a turn that
// follows a gap still sees what happened in the topic meanwhile. The window
// watermark is the conversation's stored last processed message id; without
// one the whole thread counts as missed (capped). The topic root, the quoted
// message, the bot's own replies and the current message are always excluded.
func (b *Bridge) injectMissedTopicMessages(ctx context.Context, conv *conversation, msg *feishu.Message, promptText string, att promptAttachments) (string, promptAttachments) {
	if b.feishu == nil || msg == nil || msg.ThreadID == "" || msg.MessageID == "" || !strings.Contains(conv.key, ":thread:") {
		return promptText, att
	}
	fetchCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	items, err := b.feishu.ListThreadMessages(fetchCtx, msg.ThreadID)
	cancel()
	if err != nil {
		b.debugf("list topic %s messages failed: %v", msg.ThreadID, err)
		return promptText, att
	}
	saved := b.store.Get(conv.key)
	start := 0
	if saved.LastMsgID != "" {
		for i, item := range items {
			if item.MessageID == saved.LastMsgID {
				start = i + 1
				break
			}
		}
	}
	skip := map[string]bool{msg.MessageID: true, saved.TopicRootID: true, msg.RootID: true, msg.ParentID: true}
	lines := make([]string, 0, len(items))
	for _, item := range items[start:] {
		if item.MessageID == "" || skip[item.MessageID] || item.Deleted {
			continue
		}
		if b.botOpenID != "" && item.SenderID == b.botOpenID {
			// Our own replies are already part of the session context.
			continue
		}
		text, perr := feishu.ParseContent(&feishu.Message{MsgType: item.MsgType, Content: item.Content}, b.botOpenID)
		if perr != nil || strings.TrimSpace(text) == "" {
			switch item.MsgType {
			case "image":
				text = "[图片]"
			case "file":
				text = "[文件]"
			default:
				if perr != nil {
					text = "[" + item.MsgType + " 消息]"
				} else {
					continue
				}
			}
		}
		text = strings.TrimSpace(text)
		if strings.HasPrefix(text, "/") {
			// Slash commands are handled inline, not conversation content.
			continue
		}
		sender := item.SenderID
		if sender == "" {
			sender = item.SenderType
		}
		lines = append(lines, "- <"+sender+"> "+truncateRunes(text, 800))
	}
	if len(lines) > maxMissedTopicMessages {
		lines = lines[len(lines)-maxMissedTopicMessages:]
	}
	total := 0
	for i := len(lines) - 1; i >= 0; i-- {
		total += len(lines[i])
		if total > maxMissedTopicChars {
			lines = lines[i+1:]
			break
		}
	}
	if len(lines) == 0 {
		return promptText, att
	}
	b.logger.Printf("[%s] inject %d missed topic messages (thread=%s)", conv.key, len(lines), msg.ThreadID)
	block := "[话题内未处理的消息]\n（以下是上次处理后该话题内新产生的消息，按时间排序）\n" + strings.Join(lines, "\n") + "\n\n"
	return block + promptText, att
}

func truncateRunes(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "…"
}

func (b *Bridge) conversationWorkspace(conv *conversation) string {
	if conv != nil && conv.sess != nil {
		if st := conv.sess.Status(); st.Workspace != "" {
			return st.Workspace
		}
	}
	return b.cfg.Workspace
}

func (b *Bridge) resolveTopicRootID(ctx context.Context, msg *feishu.Message) string {
	if msg.RootID != "" && msg.RootID != msg.MessageID {
		return msg.RootID
	}
	if msg.ThreadID != "" {
		fetchCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		root, err := b.feishu.GetThreadRootMessage(fetchCtx, msg.ThreadID)
		cancel()
		if err == nil && root != nil && root.MessageID != "" && root.MessageID != msg.MessageID {
			return root.MessageID
		}
		if err != nil {
			b.debugf("fetch thread %s root message failed: %v", msg.ThreadID, err)
		}
	}
	if msg.ParentID != "" && msg.ParentID != msg.MessageID {
		return msg.ParentID
	}
	return ""
}

// messageContextBlock gives fx the identifiers it needs to fetch Feishu
// context itself without guessing the chat/thread/message.
func (b *Bridge) messageContextBlock(ctx context.Context, msg *feishu.Message, topicRootID string) string {
	if msg == nil || msg.MessageID == "" {
		return ""
	}
	lines := []string{"[飞书消息上下文]", "message_id=" + msg.MessageID}
	if msg.ChatID != "" {
		lines = append(lines, "chat_id="+msg.ChatID)
		if name, mode := b.chatName(ctx, msg.ChatID); name != "" || mode != "" {
			if name != "" {
				lines = append(lines, "chat_name="+name)
			}
			if mode != "" {
				lines = append(lines, "chat_mode="+mode)
			}
		}
	}
	if msg.ChatType != "" {
		lines = append(lines, "chat_type="+msg.ChatType)
	}
	if msg.SenderOpenID != "" {
		lines = append(lines, "sender_open_id="+msg.SenderOpenID)
	}
	if msg.ThreadID != "" {
		lines = append(lines, "thread_id="+msg.ThreadID)
	}
	if msg.RootID != "" {
		lines = append(lines, "root_id="+msg.RootID)
	}
	if msg.ParentID != "" {
		lines = append(lines, "parent_id="+msg.ParentID)
	}
	quoteID := msg.ParentID
	if quoteID == "" {
		quoteID = msg.RootID
	}
	if quoteID != "" && quoteID != msg.MessageID {
		lines = append(lines, "quoted_message_id="+quoteID)
	}
	if topicRootID != "" {
		lines = append(lines, "topic_root_id="+topicRootID)
	}
	return strings.Join(lines, "\n")
}

func (b *Bridge) chatName(ctx context.Context, chatID string) (name, mode string) {
	b.chatMu.Lock()
	if info, ok := b.chatCache[chatID]; ok {
		b.chatMu.Unlock()
		return info.Name, chatModeLabel(info)
	}
	b.chatMu.Unlock()

	fetchCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	info, err := b.feishu.GetChat(fetchCtx, chatID)
	cancel()
	if err != nil {
		b.debugf("fetch chat %s failed: %v", chatID, err)
		return "", ""
	}
	b.chatMu.Lock()
	b.chatCache[chatID] = *info
	b.chatMu.Unlock()
	return info.Name, chatModeLabel(*info)
}

func chatModeLabel(info feishu.ChatInfo) string {
	if info.ChatMode == "" && info.GroupMessageType == "" {
		return ""
	}
	if info.GroupMessageType != "" {
		return info.ChatMode + "/" + info.GroupMessageType
	}
	return info.ChatMode
}

// buildPrompt resolves quoted/merge-forward messages, images and files into
// prompt text plus ACP attachments. Feishu message receive events carry only
// parent_id/root_id, image_key, file_key and a merge_forward placeholder, not
// the referenced content itself.
func (b *Bridge) buildPrompt(ctx context.Context, workspace string, msg *feishu.Message, text string) (string, promptAttachments) {
	current := promptAttachments{
		images: b.fetchMessageImages(ctx, msg.MessageID, feishu.ExtractImageKeys(msg)),
		files:  b.fetchMessageFiles(ctx, workspace, msg.MessageID, feishu.ExtractFileRefs(msg)),
	}

	if msg.MsgType == "merge_forward" {
		fetchCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		info, err := b.feishu.GetMessage(fetchCtx, msg.MessageID)
		cancel()
		if err != nil {
			b.debugf("fetch merge_forward message %s failed: %v", msg.MessageID, err)
			return text, current
		}
		expanded, mergeAtt := b.expandQuotedMessage(ctx, workspace, info)
		if expanded != "" {
			b.debugf("expanded merge_forward message %s text_len=%d images=%d files=%d", msg.MessageID, len(expanded), len(mergeAtt.images), len(mergeAtt.files))
			return expanded, current.prepend(mergeAtt)
		}
		return text, current
	}

	promptText := text

	quoteID := msg.ParentID
	if quoteID == "" {
		quoteID = msg.RootID
	}
	if quoteID != "" && quoteID != msg.MessageID {
		fetchCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		info, err := b.feishu.GetMessage(fetchCtx, quoteID)
		cancel()
		if err != nil {
			b.debugf("fetch quoted message %s failed: %v", quoteID, err)
		} else {
			if info.MessageID == "" {
				info.MessageID = quoteID
			}
			quoted, quoteAtt := b.expandQuotedMessage(ctx, workspace, info)
			if quoted != "" || len(quoteAtt.images) > 0 || len(quoteAtt.files) > 0 {
				if quoted == "" {
					if len(quoteAtt.files) > 0 {
						quoted = "用户引用了文件"
					} else {
						quoted = "用户引用了图片"
					}
				}
				promptText = "[引用消息]\n" + quoted + "\n\n[当前消息]\n" + text
				current = current.prepend(quoteAtt)
				b.debugf("quoted message %s type=%s len=%d images=%d files=%d", quoteID, info.MsgType, len(quoted), len(quoteAtt.images), len(quoteAtt.files))
			}
		}
	}
	return promptText, current
}

// expandQuotedMessage renders a fetched message, expanding merge_forward
// children into readable lines and collecting their images and files.
func (b *Bridge) expandQuotedMessage(ctx context.Context, workspace string, info *feishu.FetchedMessage) (string, promptAttachments) {
	if info == nil {
		return "", promptAttachments{}
	}
	if info.MsgType != "merge_forward" {
		return b.renderFetchedMessage(ctx, workspace, info)
	}
	if len(info.Children) == 0 {
		return "[合并转发消息：无可见内容]", promptAttachments{}
	}
	var lines []string
	var att promptAttachments
	lines = append(lines, fmt.Sprintf("合并转发消息（%d 条）：", countLeafMessages(info.Children)))
	var walk func(children []feishu.FetchedMessage, depth int)
	walk = func(children []feishu.FetchedMessage, depth int) {
		indent := strings.Repeat("  ", depth)
		for _, child := range children {
			if child.MsgType == "merge_forward" {
				lines = append(lines, indent+"- [合并转发消息]")
				walk(child.Children, depth+1)
				continue
			}
			text, childAtt := b.renderFetchedMessage(ctx, workspace, &child)
			if text == "" {
				text = "[" + child.MsgType + " 消息]"
			}
			lines = append(lines, indentMultiline(text, indent+"- ", indent+"  "))
			att.images = append(att.images, childAtt.images...)
			att.files = append(att.files, childAtt.files...)
		}
	}
	walk(info.Children, 0)
	return strings.Join(lines, "\n"), att
}

func countLeafMessages(children []feishu.FetchedMessage) int {
	count := 0
	for _, child := range children {
		if child.MsgType == "merge_forward" {
			count += countLeafMessages(child.Children)
		} else {
			count++
		}
	}
	return count
}

func indentMultiline(text, firstPrefix, restPrefix string) string {
	parts := strings.Split(text, "\n")
	for i := range parts {
		if i == 0 {
			parts[i] = firstPrefix + parts[i]
		} else {
			parts[i] = restPrefix + parts[i]
		}
	}
	return strings.Join(parts, "\n")
}

func (b *Bridge) renderFetchedMessage(ctx context.Context, workspace string, m *feishu.FetchedMessage) (string, promptAttachments) {
	if m == nil {
		return "", promptAttachments{}
	}
	if m.Deleted {
		return "[已撤回消息]", promptAttachments{}
	}
	if m.MsgType == "interactive" {
		if cached, ok := b.feishu.SentText(m.MessageID); ok {
			return cached, promptAttachments{}
		}
	}
	msgLike := &feishu.Message{MessageID: m.MessageID, MsgType: m.MsgType, Content: m.Content}
	att := promptAttachments{
		images: b.fetchMessageImages(ctx, m.MessageID, feishu.ExtractImageKeys(msgLike)),
		files:  b.fetchMessageFiles(ctx, workspace, m.MessageID, feishu.ExtractFileRefs(msgLike)),
	}
	if m.MsgType == "image" {
		return "[图片]", att
	}
	if m.MsgType == "file" {
		name := "文件"
		if refs := feishu.ExtractFileRefs(msgLike); len(refs) > 0 && strings.TrimSpace(refs[0].FileName) != "" {
			name = strings.TrimSpace(refs[0].FileName)
		}
		if len(att.files) == 0 {
			return "[文件] " + name + "（下载失败）", att
		}
		return "[文件] " + name, att
	}
	parsed, err := feishu.ParseContent(msgLike, "")
	if err == nil {
		return strings.TrimSpace(parsed), att
	}
	switch m.MsgType {
	case "audio":
		return "[语音]", att
	case "media":
		return "[视频]", att
	case "sticker":
		return "[表情]", att
	default:
		return "[" + m.MsgType + " 消息]", att
	}
}

func (b *Bridge) fetchMessageImages(ctx context.Context, messageID string, keys []string) []fxsession.Image {
	var images []fxsession.Image
	for _, key := range keys {
		fetchCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		data, mimeType, err := b.feishu.GetMessageResource(fetchCtx, messageID, key, "image")
		cancel()
		if err != nil {
			b.debugf("fetch image %s from %s failed: %v", key, messageID, err)
			continue
		}
		if len(data) == 0 {
			continue
		}
		if !strings.HasPrefix(strings.ToLower(mimeType), "image/") {
			b.debugf("fetched resource %s from %s is not an image: %s", key, messageID, mimeType)
			continue
		}
		images = append(images, fxsession.Image{
			MimeType: mimeType,
			Data:     base64.StdEncoding.EncodeToString(data),
		})
		b.debugf("attached image %s from %s mime=%s bytes=%d", key, messageID, mimeType, len(data))
	}
	return images
}

func (b *Bridge) reactReceived(messageID string) {
	emoji := strings.TrimSpace(b.cfg.ReactEmoji)
	if emoji == "" || strings.EqualFold(emoji, "none") || strings.EqualFold(emoji, "off") {
		return
	}
	b.reactMessage(messageID, emoji)
}

// reactMessage adds one emoji reaction to a message, fire-and-forget.
func (b *Bridge) reactMessage(messageID, emoji string) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := b.feishu.AddReaction(ctx, messageID, emoji); err != nil {
			b.debugf("add reaction %q to %s failed: %v", emoji, messageID, err)
		}
	}()
}

func (b *Bridge) replyText(messageID, text string) {
	content, _ := json.Marshal(map[string]string{"text": text})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := b.feishu.Reply(ctx, messageID, "text", string(content)); err != nil {
		b.logger.Printf("reply text failed: %v", err)
	}
}

// chatPrefix returns the conversation-key prefix shared by every conversation
// of the message's chat: "group:<chat_id>:" / "p2p:<sender_open_id>:".
func chatPrefix(msg *feishu.Message) string {
	if msg.ChatType == "p2p" {
		return "p2p:" + msg.SenderOpenID + ":"
	}
	return "group:" + msg.ChatID + ":"
}

// stopChatBusy cancels every other conversation of the same chat (keys with
// the prefix) that has a running turn or pending question, returning how many
// conversations a stop request reached. A bare /stop maps to the chat-wide
// key, so without this it would miss a running topic session.
func (b *Bridge) stopChatBusy(self, prefix string) int {
	b.mu.Lock()
	keys := make([]string, 0, len(b.convs))
	for k := range b.convs {
		if k != self && strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}
	b.mu.Unlock()
	stopped := 0
	for _, k := range keys {
		cancelled := b.cancelPendingForConversation(k, "已停止")
		if conv := b.lookupConversation(k); conv != nil && conv.sess.Cancel() {
			cancelled = true
		}
		if cancelled {
			stopped++
		}
	}
	return stopped
}

func (b *Bridge) statusText(key, chatID string) string {
	conv := b.lookupConversation(key)
	workspace := b.cfg.Workspace
	sessionID := "-"
	model := "-"
	busy := false
	queued := 0
	plan := b.planForChat(chatID)
	if conv != nil {
		if conv.admin.Load() {
			plan = b.adminPlan
		} else {
			plan = b.planForChat(chatID)
		}
		if conv.chatID != "" {
			chatID = conv.chatID
		}
		st := conv.sess.Status()
		workspace = st.Workspace
		if st.SessionID != "" {
			sessionID = st.SessionID
		}
		if st.Model != "" {
			if st.Provider != "" {
				model = st.Provider + "/" + st.Model
			} else {
				model = st.Model
			}
		}
		busy = st.Busy
		queued = len(conv.jobs)
	} else if saved := b.store.Get(key); saved.SessionID != "" {
		sessionID = saved.SessionID
	}
	stateText := "空闲"
	if busy {
		stateText = "处理中"
	}
	adminMode := "关闭"
	if conv != nil && conv.admin.Load() {
		adminMode = "开启（绕过 skills/工具/路径/域名/命令限制）"
	}
	replyMode := "继承群级"
	if mentionOnly, set := b.topicReplyMentionOnly(key, chatID); set && mentionOnly {
		replyMode = "仅 @ 我才回复"
	} else if set {
		replyMode = "全部"
	}
	groupModeText := "跟随配置"
	if mentionOnly, set := b.groupReplyMentionOnly(chatID); set {
		if mentionOnly {
			groupModeText = "仅 @ 我才回复"
		} else {
			groupModeText = "全部"
		}
	}
	return fmt.Sprintf("应用: %s（%s）\n会话: %s\n工作区: %s\nfx 会话: %s\n模型: %s\n状态: %s（排队 %d）\n权限模式: %s\n群策略: %s\n管理员模式: %s\n回复模式: %s（群级: %s）\nMCP: %s\nSkills: %s\nAllowedCommands: %s\nDeniedCommands: %s",
		b.cfg.AppName, b.cfg.AppID, key, workspace, sessionID, model, stateText, queued,
		b.cfg.PermissionModeForChat(chatID), b.effectiveGroupPolicy(chatID), adminMode,
		replyMode, groupModeText,
		plan.mcpFilter.String(), plan.skillsFilter.String(),
		strings.Join(plan.allowedCommands, ", "), strings.Join(plan.deniedCommands, ", "))
}

// chatProvider returns the persisted chat-level provider choice for chatID.
func (b *Bridge) chatProvider(chatID string) (string, bool) {
	return b.replyModes.Provider(chatID)
}

// appProvider returns the persisted app-level default provider.
func (b *Bridge) appProvider() (string, bool) {
	return b.replyModes.AppProvider()
}

// chatModel returns the persisted chat-level model choice for chatID.
func (b *Bridge) chatModel(chatID string) (string, bool) {
	return b.replyModes.Model(chatID)
}

// appModel returns the persisted app-level default model.
func (b *Bridge) appModel() (string, bool) {
	return b.replyModes.AppModel()
}

// effectiveDefaultProvider returns the provider new fx sessions of chatID
// start on: the chat-level choice, else the app-level default, else "" (fx
// decides).
func (b *Bridge) effectiveDefaultProvider(chatID string) string {
	if provider, ok := b.chatProvider(chatID); ok {
		return provider
	}
	if provider, ok := b.appProvider(); ok {
		return provider
	}
	return ""
}

// effectiveDefaultModel returns the model new fx sessions of chatID start on:
// the chat-level choice, else the app-level default, else "" (the provider's
// own default).
func (b *Bridge) effectiveDefaultModel(chatID string) string {
	if model, ok := b.chatModel(chatID); ok {
		return model
	}
	if model, ok := b.appModel(); ok {
		return model
	}
	return ""
}

// configChoiceSpec describes one user-configurable fx model_config option —
// "provider" (/provider) or "model" (/model). The two commands share one
// implementation: a chat-level choice (groups: admin only, persisted in
// replymodes.toml like the /mode settings) and an admin-only app-level
// default, with the chat level winning over the app level and fx deciding
// when neither exists.
type configChoiceSpec struct {
	command  string // "/provider" or "/model"
	configID string // ACP configId: "provider" or "model"
	noun     string // user-facing noun in replies: "provider" / "模型"
	// fallback describes what a cleared chat choice falls back to.
	fallback     func(chatID string) string
	chatGet      func(chatID string) (string, bool)
	chatSet      func(chatID, value string) error
	chatClear    func(chatID string) error
	appGet       func() (string, bool)
	appSet       func(value string) error
	appClear     func() error
	apply        func(*conversation, context.Context, string) error
	setPreferred func(*conversation, string)
	current      func(*fxsession.Status) string
	choices      func(*fxsession.Status) []fxsession.Choice
}

func (b *Bridge) providerSpec() configChoiceSpec {
	return configChoiceSpec{
		command:  "/provider",
		configID: "provider",
		noun:     "provider",
		fallback: func(chatID string) string {
			if provider, ok := b.appProvider(); ok {
				return "app 级默认 " + provider
			}
			return "fx 默认 provider"
		},
		chatGet:   b.chatProvider,
		chatSet:   b.replyModes.SetProvider,
		chatClear: b.replyModes.ClearProvider,
		appGet:    b.appProvider,
		appSet:    b.replyModes.SetAppProvider,
		appClear:  b.replyModes.ClearAppProvider,
		apply: func(conv *conversation, ctx context.Context, value string) error {
			return conv.sess.SetProvider(ctx, value)
		},
		setPreferred: func(conv *conversation, value string) {
			conv.sess.SetPreferredProvider(value)
		},
		current: func(st *fxsession.Status) string { return st.Provider },
		choices: func(st *fxsession.Status) []fxsession.Choice { return st.Providers },
	}
}

func (b *Bridge) modelSpec() configChoiceSpec {
	return configChoiceSpec{
		command:  "/model",
		configID: "model",
		noun:     "模型",
		fallback: func(chatID string) string {
			if model, ok := b.appModel(); ok {
				return "app 级默认 " + model
			}
			return "provider 自身默认模型"
		},
		chatGet:   b.chatModel,
		chatSet:   b.replyModes.SetModel,
		chatClear: b.replyModes.ClearModel,
		appGet:    b.appModel,
		appSet:    b.replyModes.SetAppModel,
		appClear:  b.replyModes.ClearAppModel,
		apply: func(conv *conversation, ctx context.Context, value string) error {
			return conv.sess.SetModel(ctx, value)
		},
		setPreferred: func(conv *conversation, value string) {
			conv.sess.SetPreferredModel(value)
		},
		current: func(st *fxsession.Status) string { return st.Model },
		choices: func(st *fxsession.Status) []fxsession.Choice { return st.Models },
	}
}

// configSpec maps an ACP configId back to its spec (for the worker job).
func (b *Bridge) configSpec(configID string) (configChoiceSpec, bool) {
	switch configID {
	case "provider":
		return b.providerSpec(), true
	case "model":
		return b.modelSpec(), true
	}
	return configChoiceSpec{}, false
}

// forEachChatConversation runs fn on every live conversation of chatID.
func (b *Bridge) forEachChatConversation(chatID string, fn func(*conversation)) {
	b.mu.Lock()
	convs := make([]*conversation, 0, len(b.convs))
	for _, conv := range b.convs {
		if conv.chatID == chatID {
			convs = append(convs, conv)
		}
	}
	b.mu.Unlock()
	for _, conv := range convs {
		fn(conv)
	}
}

// propagatePreferredChoice refreshes the preferred selection of every live
// conversation of chatID from the chat-/app-level settings.
func (b *Bridge) propagatePreferredChoice(chatID string, spec configChoiceSpec) {
	var preferred string
	if choice, ok := spec.chatGet(chatID); ok {
		preferred = choice
	} else if choice, ok := spec.appGet(); ok {
		preferred = choice
	}
	b.forEachChatConversation(chatID, func(conv *conversation) {
		spec.setPreferred(conv, preferred)
	})
}

// propagatePreferredChoiceAll refreshes every live conversation whose chat has
// no chat-level choice to the app-level default; returns how many
// conversations were updated.
func (b *Bridge) propagatePreferredChoiceAll(spec configChoiceSpec) int {
	appChoice, _ := spec.appGet()
	updated := 0
	b.mu.Lock()
	convs := make([]*conversation, 0, len(b.convs))
	for _, conv := range b.convs {
		convs = append(convs, conv)
	}
	b.mu.Unlock()
	for _, conv := range convs {
		if _, ok := spec.chatGet(conv.chatID); ok {
			continue
		}
		spec.setPreferred(conv, appChoice)
		updated++
	}
	return updated
}

// validateChoice checks arg against the live fx session's picker when one is
// connected (conv may be nil); an unknown name is rejected before it can be
// persisted as a chat- or app-level default.
func (b *Bridge) validateChoice(conv *conversation, spec configChoiceSpec, arg string) (string, bool) {
	if conv == nil {
		return arg, true
	}
	st := conv.sess.Status()
	available := spec.choices(&st)
	if len(available) == 0 {
		return arg, true
	}
	for _, choice := range available {
		if strings.EqualFold(choice.Value, arg) {
			return choice.Value, true
		}
	}
	return "", false
}

// handleConfigChoiceCommand implements /provider and /model: no arg shows the
// current selection and the chat-/app-level defaults; "clear" drops the
// chat-level choice; "global" views, sets or clears the app-level default;
// any other value switches the whole chat's selection (groups: admin only,
// persisted in replymodes.toml like the /mode settings).
func (b *Bridge) handleConfigChoiceCommand(key string, msg *feishu.Message, spec configChoiceSpec, arg string) {
	admin := b.cfg.IsAdminForChat(msg.ChatID, msg.SenderOpenID)
	if arg == "global" || strings.HasPrefix(arg, "global ") {
		if !admin {
			b.replyText(msg.MessageID, "仅管理员可调整 app 级 "+spec.noun+"。")
			return
		}
		b.handleConfigChoiceGlobal(key, msg, spec, strings.TrimSpace(strings.TrimPrefix(arg, "global")))
		return
	}
	if arg == "" {
		plan := b.planForMessage(msg.ChatID, key, msg.SenderOpenID, admin)
		conv := b.getConversation(key, msg.ChatID, plan)
		b.replyText(msg.MessageID, b.configChoiceText(conv, spec))
		return
	}
	if arg == "clear" {
		if msg.ChatType == "group" && !admin {
			b.replyText(msg.MessageID, "仅管理员可调整群的 "+spec.noun+"。")
			return
		}
		if err := spec.chatClear(msg.ChatID); err != nil {
			b.replyText(msg.MessageID, "清除 "+spec.noun+" 失败："+err.Error())
			return
		}
		b.propagatePreferredChoice(msg.ChatID, spec)
		b.replyText(msg.MessageID, "已清除本聊天的 "+spec.noun+" 选择，新会话回落到"+spec.fallback(msg.ChatID)+"。")
		return
	}
	// Chat-level switch: groups require an admin; p2p peers may switch freely.
	if msg.ChatType == "group" && !admin {
		b.replyText(msg.MessageID, "仅管理员可切换群的 "+spec.noun+"。")
		return
	}
	plan := b.planForMessage(msg.ChatID, key, msg.SenderOpenID, admin)
	conv := b.getConversation(key, msg.ChatID, plan)
	if canonical, ok := b.validateChoice(conv, spec, arg); !ok {
		b.replyText(msg.MessageID, "未知 "+spec.noun+"："+arg+"。可用值见 "+spec.command+"。")
		return
	} else if canonical != arg {
		arg = canonical
	}
	if err := spec.chatSet(msg.ChatID, arg); err != nil {
		b.replyText(msg.MessageID, "保存 "+spec.noun+" 失败："+err.Error())
		return
	}
	// Future sessions of every live conversation in this chat start on the
	// new selection; the issuing conversation switches its live session now.
	b.forEachChatConversation(msg.ChatID, func(c *conversation) {
		spec.setPreferred(c, arg)
	})
	b.enqueuePlanChange(conv, plan, msg)
	if conv.sess.Status().Busy {
		// fx refuses config changes mid-turn; the worker runs this job after
		// the current turn, so the switch lands between turns.
		b.replyText(msg.MessageID, "正在处理中，当前回合结束后切换 "+spec.noun+"："+arg+"。")
	}
	b.enqueue(conv, job{kind: jobConfig, msg: msg, configID: spec.configID, value: arg})
}

// handleConfigChoiceGlobal sets, views or clears the app-level default
// (admin only, reached through <command> global). The default applies to new
// fx sessions of every chat without its own chat-level choice.
func (b *Bridge) handleConfigChoiceGlobal(key string, msg *feishu.Message, spec configChoiceSpec, rest string) {
	switch {
	case rest == "":
		if choice, ok := spec.appGet(); ok {
			b.replyText(msg.MessageID, fmt.Sprintf("app 级默认 %s：%s（新会话生效；%s global clear 清除）", spec.noun, choice, spec.command))
		} else {
			b.replyText(msg.MessageID, fmt.Sprintf("app 级默认 %s：未设置（%s global <名称> 设置）", spec.noun, spec.command))
		}
	case rest == "clear" || rest == "off":
		if err := spec.appClear(); err != nil {
			b.replyText(msg.MessageID, "清除 app 级 "+spec.noun+" 失败："+err.Error())
			return
		}
		updated := b.propagatePreferredChoiceAll(spec)
		b.replyText(msg.MessageID, fmt.Sprintf("已清除 app 级默认 %s，%d 个活跃会话回落到聊天级选择或 %s。", spec.noun, updated, spec.fallback(msg.ChatID)))
	default:
		canonical, ok := b.validateChoice(b.lookupConversation(key), spec, rest)
		if !ok {
			b.replyText(msg.MessageID, "未知 "+spec.noun+"："+rest+"。可用值见 "+spec.command+"。")
			return
		}
		if err := spec.appSet(canonical); err != nil {
			b.replyText(msg.MessageID, "保存 app 级 "+spec.noun+" 失败："+err.Error())
			return
		}
		updated := b.propagatePreferredChoiceAll(spec)
		b.replyText(msg.MessageID, fmt.Sprintf("已设置 app 级默认 %s：%s（本应用所有聊天的新会话生效，有聊天级选择的聊天不受影响；已更新 %d 个活跃会话；本会话立即切换用 %s %s）。", spec.noun, canonical, updated, spec.command, canonical))
	}
}

// configChoiceText renders the <command> answer: the session's current
// selection, the chat- and app-level defaults for this option, and the values
// fx offers in its picker. Without a live fx session it spawns one so the
// answer reflects the real config options.
func (b *Bridge) configChoiceText(conv *conversation, spec configChoiceSpec) string {
	st := conv.sess.Status()
	if spec.current(&st) == "" && !conv.sess.ProcActive() {
		ctx, cancel := context.WithTimeout(b.rootCtx, 90*time.Second)
		defer cancel()
		if err := conv.sess.Connect(ctx); err != nil {
			return "查看 " + spec.noun + " 失败：" + err.Error()
		}
		st = conv.sess.Status()
	}
	chatDefault, chatSet := spec.chatGet(conv.chatID)
	appDefault, appSet := spec.appGet()
	chatText, appText := "未设置", "未设置"
	if chatSet {
		chatText = chatDefault
	}
	if appSet {
		appText = appDefault
	}
	reply := fmt.Sprintf("当前 %s：%s", spec.noun, dashIfEmpty(spec.current(&st)))
	if spec.configID == "model" {
		reply += fmt.Sprintf("\n当前 provider：%s", dashIfEmpty(st.Provider))
	} else {
		reply += fmt.Sprintf("\n当前模型：%s", dashIfEmpty(st.Model))
	}
	reply += "\n聊天级默认：" + chatText + "\napp 级默认：" + appText
	if available := spec.choices(&st); len(available) > 0 {
		reply += "\n可用 " + spec.noun + "：" + b.choiceList(available)
	}
	reply += fmt.Sprintf("\n用法：%s <名称> 切换本聊天；%s clear 清除聊天级；%s global <名称> 设置 app 级默认。", spec.command, spec.command, spec.command)
	return reply
}

// dashIfEmpty renders an unset session value as a dash.
func dashIfEmpty(value string) string {
	if value == "" {
		return "-"
	}
	return value
}

// choiceList joins option values, bounded: fx model catalogs can be long, so
// long lists are cut with their total count.
func (b *Bridge) choiceList(choices []fxsession.Choice) string {
	const maxListed = 15
	values := make([]string, 0, min(len(choices), maxListed))
	for _, choice := range choices[:min(len(choices), maxListed)] {
		values = append(values, choice.Value)
	}
	joined := strings.Join(values, "、")
	if len(choices) > maxListed {
		joined += fmt.Sprintf("…共 %d 个", len(choices))
	}
	return joined
}

// applyConfigSwitch performs the live config switch the worker queued for a
// chat-level /provider or /model command. fx refuses config changes mid-turn;
// the worker only runs this job between turns.
func (b *Bridge) applyConfigSwitch(conv *conversation, msg *feishu.Message, configID, value string) {
	b.touchActivity(conv)
	spec, ok := b.configSpec(configID)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(b.rootCtx, 90*time.Second)
	err := spec.apply(conv, ctx, value)
	cancel()
	if err != nil {
		b.replyText(msg.MessageID, "切换 "+spec.noun+" 失败："+err.Error())
		return
	}
	st := conv.sess.Status()
	scope := "本聊天默认已更新"
	if msg.ChatType == "group" {
		scope += "，其他话题在新会话生效"
	}
	reply := fmt.Sprintf("已切换 %s：%s（%s）\n当前：%s / %s", spec.noun, spec.current(&st), scope, dashIfEmpty(st.Provider), dashIfEmpty(st.Model))
	if hint := b.topicHint(msg); hint != "" {
		reply += "\n" + hint
	}
	b.replyTextAuto(b.rootCtx, msg, reply)
}

// handleProviderCommand handles /provider.
func (b *Bridge) handleProviderCommand(key string, msg *feishu.Message, arg string) {
	b.handleConfigChoiceCommand(key, msg, b.providerSpec(), arg)
}

// handleModelCommand handles /model.
func (b *Bridge) handleModelCommand(key string, msg *feishu.Message, arg string) {
	b.handleConfigChoiceCommand(key, msg, b.modelSpec(), arg)
}

const helpText = `/new — 新建 fx 会话（结束当前会话并立即创建新会话；工作区回落到全局配置的 workspace）
/stop — 停止当前会话的处理；在话题外发送时停止本群/本单聊所有正在处理的会话
/status — 查看会话、工作区和模型
/workspace <目录> — 切换工作区（会重置当前会话）
/reply [always|mention|default] — 切换当前话题回复模式（内存内有效）
/reply group [always|mention|default] — 切换整个群（持久化，管理员）
/mode [topic|shared] — 切换会话模式（群聊需管理员；单聊可直接切换，持久化）：topic=@ 创建新话题会话（默认）；shared=所有消息共享一个会话，/new 重置，间隔超过 sessionGapAskSec 的新消息按 sessionGapAutoReset 自动开新会话或先询问
/queue [wait|steer|interrupt] — 切换队列策略（群聊需管理员；单聊可直接切换，持久化）：steer=忙时新消息转发给运行中的回合（默认）；interrupt=忙时打断当前处理；wait=忙时排队等待
/provider — 查看当前 provider、模型及聊天级/app 级默认
/provider <名称> — 切换本聊天的 provider（持久化；群聊需管理员；当前会话立即生效，其他话题在新会话生效；/new 后保持）
/provider clear — 清除本聊天的 provider 选择（群聊需管理员），回落到 app 级默认或 fx 默认
/provider global <名称> — 设置 app 级默认 provider（管理员；本应用所有聊天的新会话生效，有聊天级选择的聊天除外）
/provider global clear — 清除 app 级默认 provider（管理员）
/model — 查看当前模型及聊天级/app 级默认
/model <名称> — 切换本聊天的模型（持久化；群聊需管理员；当前会话立即生效，其他话题在新会话生效；需为当前 provider 支持的模型）
/model clear — 清除本聊天的模型选择（群聊需管理员），回落到 app 级默认或 provider 自身默认
/model global <名称> — 设置 app 级默认模型（管理员；本应用所有聊天的新会话生效，有聊天级选择的聊天除外）
/model global clear — 清除 app 级默认模型（管理员）
/help — 显示帮助

群聊上下文规则：
- 机器人回复会自动创建话题：在该话题内直接发言（无需 @）即延续上下文
- 引用/回复机器人的消息 → 同样延续该话题的会话上下文
- 直接 @ 机器人（不在话题内）→ 开启全新会话并创建新话题
- 消息里 @ 了其他成员（而不是我）时，机器人不打扰；@ 机器人则会响应
- /reply mention 让当前话题只 @ 才回复；/reply always 恢复
- 单聊（p2p）无此限制，整个会话共享上下文，/new 才重置

直接发送文字即可与 fx 对话。`

func messageFromEvent(e *larkim.P2MessageReceiveV1) *feishu.Message {
	if e == nil || e.Event == nil || e.Event.Message == nil {
		return nil
	}
	str := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	m := e.Event.Message
	msg := &feishu.Message{
		MessageID: str(m.MessageId),
		ChatID:    str(m.ChatId),
		ChatType:  str(m.ChatType),
		ThreadID:  str(m.ThreadId),
		RootID:    str(m.RootId),
		ParentID:  str(m.ParentId),
		MsgType:   str(m.MessageType),
		Content:   str(m.Content),
	}
	if e.Event.Sender != nil {
		msg.SenderType = str(e.Event.Sender.SenderType)
		if e.Event.Sender.SenderId != nil {
			msg.SenderOpenID = str(e.Event.Sender.SenderId.OpenId)
		}
	}
	for _, item := range m.Mentions {
		if item == nil {
			continue
		}
		mention := feishu.Mention{
			Key:           str(item.Key),
			Name:          str(item.Name),
			MentionedType: str(item.MentionedType),
		}
		if item.Id != nil {
			mention.OpenID = str(item.Id.OpenId)
			mention.UnionID = str(item.Id.UnionId)
			mention.UserID = str(item.Id.UserId)
		}
		msg.Mentions = append(msg.Mentions, mention)
	}
	if msg.MessageID == "" {
		return nil
	}
	return msg
}
