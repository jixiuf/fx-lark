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
)

type job struct {
	kind      jobKind
	msg       *feishu.Message
	text      string
	workspace string
	plan      capabilityPlan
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
	sender atomic.Value
	// turns counts completed prompt turns for WaitTurns.
	turns    atomic.Int64
	mcpToken string
	sess     *fxsession.Session
	jobs     chan job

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
	cfg        *config.Config
	feishu     *feishu.Client
	store      *state.Store
	logger     *log.Logger
	debugf     func(string, ...any)
	botOpenID  string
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
	initErr     error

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
	return b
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
	if msg.SenderType != "" && msg.SenderType != "user" {
		b.debugf("ignore %s sender message=%s", msg.SenderType, msg.MessageID)
		return
	}
	if !b.claim(msg.MessageID) {
		b.debugf("duplicate message ignored: %s", msg.MessageID)
		return
	}
	groupPolicy := b.cfg.GroupPolicyForChat(msg.ChatID)
	text, err := feishu.ParseContent(msg, b.botOpenID)
	engaged := b.engagedTopic(feishu.ConversationKey(msg))
	if err != nil {
		if msg.ChatType == "group" {
			mentioned := msg.IsMentioned(b.botOpenID)
			if groupPolicy != "open" && !mentioned && !engaged {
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
		if groupPolicy != "open" && !mentioned && !engaged && !isSlashCommand(text) {
			b.debugf("group message ignored (not mentioned): %s", msg.MessageID)
			return
		}
	}

	// Acknowledge receipt with one emoji reaction before processing.
	b.reactReceived(msg.MessageID)

	rawPreview := msg.Content
	if len(rawPreview) > 500 {
		rawPreview = rawPreview[:500] + "…"
	}
	b.debugf("message %s key=%s chat=%s type=%s len=%d parent=%s root=%s thread=%s raw=%q",
		msg.MessageID, feishu.ConversationKey(msg), msg.ChatType, msg.MsgType, len(text),
		msg.ParentID, msg.RootID, msg.ThreadID, rawPreview)

	key := feishu.ConversationKey(msg)

	// Immediate commands, handled even while a turn runs.
	if cmd == "/stop" {
		pendingCancelled := b.cancelPendingForConversation(key, "已停止")
		cancelled := pendingCancelled
		if conv := b.lookupConversation(key); conv != nil && conv.sess.Cancel() {
			cancelled = true
		}
		if cancelled {
			b.replyText(msg.MessageID, "已发送停止请求。")
		} else {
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

	admin := b.cfg.IsAdminForChat(msg.ChatID, msg.SenderOpenID)
	plan := b.planForMessage(msg.ChatID, key, msg.SenderOpenID, admin)
	conv := b.getConversation(key, msg.ChatID, plan)
	if cmd == "/new" {
		b.cancelPendingForConversation(key, "已开始新会话")
		b.enqueuePlanChange(conv, plan, msg)
		conv.sess.Cancel()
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
	// so the sender's capability plan is not switched here.
	if pending := b.pendingForKey(key); pending != nil {
		if text == "" {
			return
		}
		b.resolvePending(pending, text, false, "", msg.SenderOpenID)
		return
	}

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

	b.enqueuePlanChange(conv, plan, msg)
	b.enqueue(conv, job{kind: jobPrompt, msg: msg, text: text})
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
	case "/new", "/stop", "/status", "/help", "/commands":
		return true
	}
	return strings.HasPrefix(cmd, "/workspace")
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
	sess.ProfileMCPServers = plan.profileMCP.UseProfileAll
	sess.ExtraMCPServers = plan.profileMCP.Servers
	sess.SystemPrompt = b.cfg.SystemPromptForChat(chatID)
	if !plan.skillsFilter.IsAll() {
		sess.ExtraEnv = append(sess.ExtraEnv, skillhook.EnvFilter+"="+plan.skillsFilter.String())
	}
	sess.ExtraEnv = append(sess.ExtraEnv, plan.policy().Env()...)
	return sess
}

// registerBridgeMCP attaches a fresh loopback MCP endpoint (ask_user and
// request_bypass) for one conversation key. It returns the endpoint URL and
// its token. The endpoint is attached for every plan so request_bypass stays
// reachable even in mcp=none chats; ask_user itself is gated by feishuMCP.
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
		default:
			return b.handleAskTool(ctx, key, args)
		}
	})
	return qSrv.URL(token), token
}

// UseContext binds ctx as the bridge root context for direct API use (CLI
// prompt injection) before conversations are created; Run binds its own.
func (b *Bridge) UseContext(ctx context.Context) {
	b.rootCtx, b.cancelRoot = context.WithCancel(ctx)
}

// InitErr reports the error that made the bridge unusable, if any.
func (b *Bridge) InitErr() error {
	return b.initErr
}

// InjectUserPrompt enqueues a synthetic user message into the conversation it
// maps to, as if the user had sent it in Feishu: topic/thread sessions resolve
// from msg.RootID, the capability plan follows the sender (admins and bypass
// grants apply), the response streams anchored at msg.MessageID, and message
// deduplication is skipped so the same anchor can be reused. Returns the
// conversation key.
func (b *Bridge) InjectUserPrompt(msg *feishu.Message, text string) (string, error) {
	if b.initErr != nil {
		return "", b.initErr
	}
	if msg == nil || msg.ChatID == "" {
		return "", fmt.Errorf("message missing chat id")
	}
	if msg.SenderType == "" {
		msg.SenderType = "user"
	}
	key := feishu.ConversationKey(msg)
	admin := b.cfg.IsAdminForChat(msg.ChatID, msg.SenderOpenID)
	plan := b.planForMessage(msg.ChatID, key, msg.SenderOpenID, admin)
	conv := b.getConversation(key, msg.ChatID, plan)
	b.enqueuePlanChange(conv, plan, msg)
	b.enqueue(conv, job{kind: jobPrompt, msg: msg, text: strings.TrimSpace(text)})
	return key, nil
}

// CompletedTurns reports how many prompt turns have finished for key.
func (b *Bridge) CompletedTurns(key string) int64 {
	if conv := b.lookupConversation(key); conv != nil {
		return conv.turns.Load()
	}
	return 0
}

// WaitTurns blocks until key completes at least n more prompt turns than
// baseline (take the baseline from CompletedTurns before injecting); returns
// false when the deadline passes first.
func (b *Bridge) WaitTurns(key string, baseline int64, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		if b.CompletedTurns(key) >= baseline+1 {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(200 * time.Millisecond)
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
				conv.turns.Add(1)
			case jobReset:
				b.touchActivity(conv)
				// /new is a full reset: fall back to the configured global
				// workspace, so changing workspace in config.toml applies to
				// existing conversations with /new instead of being pinned to
				// the saved per-conversation workspace forever.
				if b.cfg.Workspace != "" {
					conv.sess.SetWorkspace(b.cfg.Workspace)
				}
				conv.sess.Reset(b.rootCtx)
				ctx, cancel := context.WithTimeout(b.rootCtx, 90*time.Second)
				err := conv.sess.Connect(ctx)
				cancel()
				if err != nil {
					b.replyText(j.msg.MessageID, "已结束旧会话，但新建 fx 会话失败："+err.Error())
					break
				}
				st := conv.sess.Status()
				if st.SessionID != "" {
					reply := fmt.Sprintf("已开始新会话。\n会话 ID: %s\n工作区: %s", st.SessionID, st.Workspace)
					if hint := topicHint(j.msg); hint != "" {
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
				if hint := topicHint(j.msg); hint != "" {
					reply += "\n" + hint
				}
				b.replyTextAuto(b.rootCtx, j.msg, reply)
			case jobCapabilities:
				b.touchActivity(conv)
				b.applyCapabilities(conv, j.plan)
			case jobIdleReap:
				b.reapIfIdle(conv)
			}
		}
	}
}

// topicHint returns a reminder appended to bot replies in group chats when the
// user message is a bare top-level mention (no thread/root/parent): the bot
// creates a topic with its reply, and replying inside that topic keeps the
// context while another bare mention starts a fresh session. P2P chats and
// in-thread replies share context already and get no hint.
func topicHint(msg *feishu.Message) string {
	if msg == nil || msg.ChatType == "p2p" {
		return ""
	}
	if msg.ThreadID != "" || msg.RootID != "" || msg.ParentID != "" {
		return ""
	}
	return "💡 已为本次对话创建话题：在该话题内引用/回复即可继续（无需 @），上下文会延续；直接再次 @ 机器人会创建新话题（全新会话）。"
}

// replyInThread reports whether the bot's reply should ask Feishu to create a
// topic (reply_in_thread=true). Only bare top-level group mentions qualify;
// p2p chats have one shared session, replies and threads already carry their
// topic, and topic-form groups make every message a topic by itself.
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

func (b *Bridge) replyInThread(ctx context.Context, msg *feishu.Message) bool {
	if msg == nil || msg.ChatType != "group" {
		return false
	}
	if msg.ThreadID != "" || msg.RootID != "" || msg.ParentID != "" {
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

func (b *Bridge) processPrompt(ctx context.Context, conv *conversation, msg *feishu.Message, text string) {
	conv.setCurrentSender(msg.SenderOpenID)
	defer conv.setCurrentSender("")
	conv.setReplyTarget(msg.MessageID)
	defer conv.setReplyTarget("")
	defer b.cancelPendingForConversation(conv.key, "已结束")

	runID := fmt.Sprintf("%d", time.Now().UnixNano())
	rep := reply.New(b.feishu, msg.MessageID, conv.key, runID, b.cfg.StreamingEnabled(), b.replyInThread(ctx, msg), b.logger.Printf)
	rep.Start(ctx)

	workspace := b.conversationWorkspace(conv)
	promptText, att := b.buildPrompt(ctx, workspace, msg, text)
	promptText, att, injectedRootID := b.injectTopicRoot(ctx, conv, msg, promptText, att)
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
	}
	finishCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err != nil {
		if ctx.Err() != nil {
			rep.Finish(finishCtx, "", card.StatusStopped, "")
			return
		}
		b.logger.Printf("[%s] prompt failed: %v", conv.key, err)
		rep.Finish(finishCtx, "", card.StatusFailed, err.Error())
		return
	}
	switch result.StopReason {
	case "cancelled":
		rep.Finish(finishCtx, "", card.StatusStopped, "")
	case "end_turn", "max_tokens", "":
		if hint := topicHint(msg); hint != "" {
			rep.Append("\n\n" + hint)
		}
		rep.Finish(finishCtx, "", card.StatusDone, "")
	default:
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
	return fmt.Sprintf("应用: %s（%s）\n会话: %s\n工作区: %s\nfx 会话: %s\n模型: %s\n状态: %s（排队 %d）\n权限模式: %s\n群策略: %s\n管理员模式: %s\nMCP: %s\nSkills: %s\nAllowedCommands: %s\nDeniedCommands: %s",
		b.cfg.AppName, b.cfg.AppID, key, workspace, sessionID, model, stateText, queued,
		b.cfg.PermissionModeForChat(chatID), b.cfg.GroupPolicyForChat(chatID), adminMode,
		plan.mcpFilter.String(), plan.skillsFilter.String(),
		strings.Join(plan.allowedCommands, ", "), strings.Join(plan.deniedCommands, ", "))
}

const helpText = `/new — 新建 fx 会话（结束当前会话并立即创建新会话；工作区回落到全局配置的 workspace）
/stop — 停止当前回复
/status — 查看会话、工作区和模型
/workspace <目录> — 切换工作区（会重置当前会话）
/help — 显示帮助

群聊上下文规则：
- 机器人回复会自动创建话题：在该话题内直接发言（无需 @）即延续上下文
- 引用/回复机器人的消息 → 同样延续该话题的会话上下文
- 直接 @ 机器人（不在话题内）→ 开启全新会话并创建新话题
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
