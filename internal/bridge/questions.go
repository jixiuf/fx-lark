package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	larkcallback "github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"

	"fx-lark/internal/ask"
	"fx-lark/internal/bypass"
	"fx-lark/internal/card"
	"fx-lark/internal/mcphttp"
	"fx-lark/internal/routing"
)

type questionOutcome struct {
	answer    string
	cancelled bool
}

const (
	pendingKindAsk    = "ask"
	pendingKindBypass = "bypass"
)

// Fixed bypass approval card options.
const (
	bypassApproveSelf = "允许（仅请求者）"
	bypassApproveAll  = "允许（所有人）"
	bypassDeny        = "拒绝"
)

type pendingQuestion struct {
	qid      string
	key      string
	qi       int
	total    int
	question ask.Question
	kind     string // pendingKindAsk or pendingKindBypass

	// Bypass request metadata; only set when kind == pendingKindBypass.
	restriction string
	scope       string // topic | group
	requester   string

	cardID string // interactive message id of the question card

	mu       sync.Mutex
	selected map[int]bool
	resolved bool
	// answeredBy is the open_id of whoever resolved the question (card
	// operator or text-reply sender); empty when nobody answered.
	answeredBy     string
	finalAnswer    string
	finalNote      string
	finalCancelled bool
	ch             chan questionOutcome
}

func (b *Bridge) ensureQuestionServer() (*mcphttp.Server, error) {
	b.qMu.Lock()
	defer b.qMu.Unlock()
	if b.qServer != nil {
		return b.qServer, nil
	}
	srv, err := mcphttp.New()
	if err != nil {
		return nil, err
	}
	b.qServer = srv
	return srv, nil
}

func (b *Bridge) registerPending(p *pendingQuestion) error {
	b.qMu.Lock()
	defer b.qMu.Unlock()
	if existing := b.pendingByKey[p.key]; existing != nil {
		return fmt.Errorf("conversation already has a pending question")
	}
	b.pendingByID[p.qid] = p
	b.pendingByKey[p.key] = p
	return nil
}

func (b *Bridge) unregisterPending(p *pendingQuestion) {
	b.qMu.Lock()
	if b.pendingByID[p.qid] == p {
		delete(b.pendingByID, p.qid)
	}
	if b.pendingByKey[p.key] == p {
		delete(b.pendingByKey, p.key)
	}
	b.qMu.Unlock()
}

func (b *Bridge) lookupPending(qid string) *pendingQuestion {
	b.qMu.Lock()
	defer b.qMu.Unlock()
	return b.pendingByID[qid]
}

// acceptsText reports whether a plain text message may answer this pending
// question. ask_user questions do; bypass approvals require an administrator
// action.
func (p *pendingQuestion) acceptsText() bool {
	return p.kind == pendingKindAsk
}

func (b *Bridge) pendingForKey(key string) *pendingQuestion {
	b.qMu.Lock()
	defer b.qMu.Unlock()
	return b.pendingByKey[key]
}

func (b *Bridge) dropPending(p *pendingQuestion) {
	p.mu.Lock()
	p.resolved = true
	p.mu.Unlock()
	b.unregisterPending(p)
}

// handleAskTool is the MCP ask_user tool implementation. Questions are asked
// one card at a time; each card waits for a button click, multi-select submit,
// or a text reply from the same conversation.
func (b *Bridge) handleAskTool(ctx context.Context, key string, rawArgs json.RawMessage) (string, error) {
	args, err := ask.ParseArgs(rawArgs)
	if err != nil {
		return "", err
	}
	conv := b.lookupConversation(key)
	if conv == nil {
		return "", fmt.Errorf("conversation not found")
	}
	if !conv.feishuMCP.Load() {
		return "", fmt.Errorf("当前会话未启用 ask_user（mcp 过滤不含 feishu）；如需绕过限制可改用 request_bypass")
	}
	replyTo := conv.replyTarget()
	if replyTo == "" {
		return "", fmt.Errorf("no active user message to reply to")
	}

	answers := make([]string, 0, len(args.Questions))
	for i, q := range args.Questions {
		answer, cancelled, err := b.askQuestionCard(ctx, pendingKindAsk, key, replyTo, q, i, len(args.Questions))
		if err != nil {
			return "", err
		}
		if cancelled {
			return ask.CancelSentinel, nil
		}
		answers = append(answers, answer)
	}
	return ask.EncodeAnswers(args.Questions, answers), nil
}

// askQuestionCard renders one question card and waits for a button click,
// multi-select submit, or a text reply from the conversation. cancelled is
// true when the card was cancelled or the wait timed out.
func (b *Bridge) askQuestionCard(ctx context.Context, kind, key, replyTo string, q ask.Question, qi, total int) (answer string, cancelled bool, err error) {
	p := &pendingQuestion{
		qid:      mcphttp.RandomToken(),
		key:      key,
		qi:       qi,
		total:    total,
		question: q,
		kind:     kind,
		selected: make(map[int]bool),
		ch:       make(chan questionOutcome, 1),
	}
	conv := b.lookupConversation(key)
	if conv == nil || conv.actor == nil {
		return "", false, fmt.Errorf("conversation not ready")
	}
	if err := conv.actor.registerQuestion(ctx, p); err != nil {
		return "", false, err
	}
	if err := b.sendQuestionCard(ctx, replyTo, p); err != nil {
		b.dropPending(p)
		return "", false, err
	}

	timeout := time.Duration(b.cfg.QuestionTimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case outcome := <-p.ch:
		return outcome.answer, outcome.cancelled, nil
	case <-timer.C:
		b.resolvePending(p, "", true, "等待超时", "")
		return "", true, nil
	case <-ctx.Done():
		b.resolvePending(p, "", true, "已取消", "")
		return "", false, ctx.Err()
	}
}

// handleBypassRequest is the MCP request_bypass tool implementation: it sends
// an approval card and waits for an admin's decision. Approval records a
// bypass grant (topic scope in memory, group scope persisted) for the
// requesting sender.
func (b *Bridge) handleBypassRequest(ctx context.Context, key string, rawArgs json.RawMessage) (string, error) {
	var args struct {
		Restriction string `json:"restriction"`
		Scope       string `json:"scope"`
		Reason      string `json:"reason"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return "", fmt.Errorf("解析参数失败: %w", err)
	}
	restriction := bypass.NormalizeType(args.Restriction)
	if !bypass.ValidType(restriction) {
		return "", fmt.Errorf("restriction 必须是 all / skills / tools / paths / domains / commands")
	}
	scope := strings.ToLower(strings.TrimSpace(args.Scope))
	if scope != "topic" && scope != "group" {
		return "", fmt.Errorf(`scope 必须是 "topic"（当前话题，内存记录）或 "group"（整个群，写入配置）`)
	}
	conv := b.lookupConversation(key)
	if conv == nil {
		return "", fmt.Errorf("conversation not found")
	}
	chatID := conv.chatID
	requester := conv.currentSender()
	if requester == "" {
		return "", fmt.Errorf("无法确定请求者身份")
	}
	if len(b.cfg.AdminsForChat(chatID)) == 0 {
		return "", fmt.Errorf("当前聊天未配置 admins，无法发起绕过审批")
	}
	replyTo := conv.replyTarget()
	if replyTo == "" {
		return "", fmt.Errorf("no active user message to reply to")
	}

	scopeText := "当前话题会话"
	if scope == "group" {
		scopeText = "整个群（写入配置，重启后仍生效）"
	}
	question := fmt.Sprintf("管理员审批：允许仅请求者 %s 在%s绕过 %s 限制？\n原因: %s\n仅管理员选择“允许”有效，其他人的点击会被拒绝。",
		requester, scopeText, restriction, strings.TrimSpace(args.Reason))

	p := &pendingQuestion{
		qid:         mcphttp.RandomToken(),
		key:         key,
		question:    ask.Question{Header: "权限审批", Question: question, Options: []ask.Option{{Label: bypassApproveSelf}, {Label: bypassApproveAll}, {Label: bypassDeny}}},
		kind:        pendingKindBypass,
		restriction: restriction,
		scope:       scope,
		requester:   requester,
		selected:    make(map[int]bool),
		ch:          make(chan questionOutcome, 1),
	}
	if conv.actor == nil {
		return "", fmt.Errorf("conversation not ready")
	}
	if err := conv.actor.registerQuestion(ctx, p); err != nil {
		return "", err
	}
	if err := b.sendQuestionCard(ctx, replyTo, p); err != nil {
		b.dropPending(p)
		return "", err
	}

	timeout := time.Duration(b.cfg.QuestionTimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	timer := time.NewTimer(timeout)
	var outcome questionOutcome
	select {
	case outcome = <-p.ch:
		timer.Stop()
	case <-timer.C:
		b.resolvePending(p, "", true, "等待超时", "")
		return "审批超时，未获得绕过授权。", nil
	case <-ctx.Done():
		timer.Stop()
		b.resolvePending(p, "", true, "已取消", "")
		return "", ctx.Err()
	}

	approvedBy := p.answeredBy
	if approvedBy == "" {
		return "已拒绝：无法确认审批人身份。", nil
	}
	if !b.cfg.IsAdminForChat(chatID, approvedBy) {
		return "已拒绝：点击或回复者不是管理员，仅管理员可批准绕过。", nil
	}
	if strings.Contains(outcome.answer, "拒绝") || outcome.cancelled {
		return "已拒绝：管理员未批准该绕过。", nil
	}
	target := requester
	if strings.Contains(outcome.answer, "所有人") {
		target = ""
	}
	grant := bypass.Grant{
		ChatID:     chatID,
		Type:       restriction,
		OpenID:     target,
		Reason:     strings.TrimSpace(args.Reason),
		ApprovedBy: approvedBy,
		CreatedAt:  time.Now().Format(time.RFC3339),
	}
	switch scope {
	case "group":
		if err := b.bypass.AddGroupGrant(grant); err != nil {
			return "", fmt.Errorf("写入群级授权失败: %w", err)
		}
	default:
		b.addTopicGrant(key, grant)
	}
	return fmt.Sprintf("已批准：%s（审批人 %s）。\n该授权从下一条消息开始生效，请告知用户重新发送请求以应用新的能力。", grant.Describe(), approvedBy), nil
}

// addTopicGrant records an in-memory topic-scoped grant for one conversation.
func (b *Bridge) addTopicGrant(key string, grant bypass.Grant) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.topicGrants[key] = append(b.topicGrants[key], grant)
}

// topicGrantsFor returns the in-memory grants recorded for key that cover
// sender.
func (b *Bridge) topicGrantsFor(key, sender string) []bypass.Grant {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []bypass.Grant
	for _, g := range b.topicGrants[key] {
		if g.OpenID != "" && g.OpenID != sender {
			continue
		}
		out = append(out, g)
	}
	return out
}

func (b *Bridge) sendQuestionCard(ctx context.Context, replyTo string, p *pendingQuestion) error {
	cardJSON := b.buildQuestionCard(p, card.QuestionOpen, "", "")
	encoded, err := json.Marshal(cardJSON)
	if err != nil {
		return fmt.Errorf("encode question card: %w", err)
	}
	replyCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	messageID, err := b.feishu.Reply(replyCtx, replyTo, "interactive", string(encoded))
	if err != nil {
		return fmt.Errorf("send question card: %w", err)
	}
	p.mu.Lock()
	p.cardID = messageID
	resolved := p.resolved
	answer := p.finalAnswer
	note := p.finalNote
	cancelled := p.finalCancelled
	p.mu.Unlock()
	if conv := b.lookupConversation(p.key); conv != nil {
		if err := b.router.Bind(routing.ConversationID(p.key), routing.Surface{ChatID: conv.chatID, MessageID: messageID}); err != nil {
			b.logger.Printf("[%s] persist question surface failed: %v", p.key, err)
		}
	}
	if resolved {
		// Stop/cancel may resolve the question while Feishu is still sending the
		// card. Finalize the late card immediately so it cannot remain actionable
		// after its qid has left the registry.
		status := card.QuestionAnswered
		if cancelled {
			status = card.QuestionCancelled
		}
		finalCard := b.buildQuestionCard(p, status, answer, note)
		if err := b.updateQuestionCard(p, finalCard); err != nil {
			b.logger.Printf("[%s] finalize late question card failed: %v", p.key, err)
		}
	}
	return nil
}

func (b *Bridge) buildQuestionCard(p *pendingQuestion, status, answer, note string) map[string]any {
	p.mu.Lock()
	selected := make(map[int]bool, len(p.selected))
	for k, v := range p.selected {
		selected[k] = v
	}
	p.mu.Unlock()

	options := make([]string, len(p.question.Options))
	descriptions := make([]string, len(p.question.Options))
	for i, opt := range p.question.Options {
		options[i] = opt.Label
		descriptions[i] = opt.Description
	}
	return card.BuildQuestionCard(card.QuestionCardState{
		Header:       p.question.Header,
		Question:     p.question.Question,
		Options:      options,
		Descriptions: descriptions,
		MultiSelect:  p.question.MultiSelect,
		Selected:     selected,
		Index:        p.qi,
		Total:        p.total,
		Status:       status,
		Answer:       answer,
		Note:         note,
	}, p.qid)
}

func (b *Bridge) updateQuestionCard(p *pendingQuestion, cardJSON map[string]any) error {
	p.mu.Lock()
	messageID := p.cardID
	p.mu.Unlock()
	if messageID == "" {
		return errors.New("question card message id missing")
	}
	encoded, err := json.Marshal(cardJSON)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return b.feishu.PatchMessage(ctx, messageID, string(encoded))
}

// resolvePendingWithCard marks the question answered/cancelled, wakes the
// waiting tool call, and returns the final card. answeredBy records the
// open_id of whoever answered (card operator or text-reply sender). Callers
// responding to a card action return this card directly in the callback
// response so the Feishu client does not redraw the stale card; other callers
// push it with UpdateCard.
func (b *Bridge) resolvePendingWithCard(p *pendingQuestion, answer string, cancelled bool, note string, answeredBy string) (map[string]any, bool) {
	p.mu.Lock()
	if p.resolved {
		p.mu.Unlock()
		return nil, false
	}
	p.resolved = true
	p.answeredBy = answeredBy
	p.finalAnswer = answer
	p.finalNote = note
	p.finalCancelled = cancelled
	p.mu.Unlock()

	b.unregisterPending(p)
	status := card.QuestionAnswered
	if cancelled {
		status = card.QuestionCancelled
	}
	finalCard := b.buildQuestionCard(p, status, answer, note)
	p.mu.Lock()
	cardSent := p.cardID != ""
	p.mu.Unlock()
	if answer != "" && !cancelled && p.kind == pendingKindAsk {
		// Record the Q&A on the running turn's streaming card BEFORE waking
		// the tool call, so the record stays above the agent's continued
		// output. The question card is removed afterwards (or finalized by
		// sendQuestionCard if it is still being sent).
		b.recordAnsweredQuestion(p, answer)
	}
	if cardSent {
		if cancelled {
			// Keep cancelled cards: nothing was answered, so nothing to merge.
			b.resolveQuestionCard(p, false)
		} else {
			b.resolveQuestionCard(p, true)
		}
	}
	select {
	case p.ch <- questionOutcome{answer: answer, cancelled: cancelled}:
	default:
	}
	return finalCard, true
}

// questionRecord renders the answered question as one block for the streaming
// card of the running turn: the card then carries the whole Q&A history
// instead of the trail of separate question cards. Every option is listed and
// the chosen ones are marked — the answer alone would hide what the question
// was even asking about. note is the sized heading line; body (options and
// answer) renders at the default body size below it.
func questionRecord(q ask.Question, answer string) (note, body string) {
	question := strings.TrimSpace(q.Question)
	if strings.TrimSpace(q.Header) != "" {
		question = strings.TrimSpace(q.Header) + "：" + question
	}
	note = "❓ " + truncateRunes(question, 300)
	// Mark the chosen options. Single-select answers and card clicks carry
	// one label, so an exact match is authoritative; only multi-select answers
	// (labels joined with "、" by selectedAnswer) need the split fallback,
	// which would mis-mark a label that itself contains "、".
	var chosen []string
	for _, a := range strings.Split(answer, "、") {
		if trimmed := strings.TrimSpace(a); trimmed != "" {
			chosen = append(chosen, trimmed)
		}
	}
	isChosen := func(label string) bool {
		if answer == label {
			return true
		}
		for _, a := range chosen {
			if a == label {
				return true
			}
		}
		return false
	}
	var b strings.Builder
	for _, opt := range q.Options {
		mark := "☐"
		if isChosen(opt.Label) {
			mark = "☑️"
		}
		b.WriteString("\n- ")
		b.WriteString(mark + " " + truncateRunes(opt.Label, 100))
	}
	b.WriteString("\n✅ 回答：")
	b.WriteString(truncateRunes(strings.TrimSpace(answer), 500))
	return note, strings.TrimPrefix(b.String(), "\n")
}

// recordAnsweredQuestion pins the answered question onto the streaming card
// the user is watching and deletes the separate question card. The block runs
// before the tool call wakes so the record stays above the agent's continued
// output. The delete runs asynchronously so card callbacks return promptly;
// when the card has not finished sending yet, resolveQuestionCard finalizes it
// once the send completes instead.
func (b *Bridge) recordAnsweredQuestion(p *pendingQuestion, answer string) {
	conv := b.lookupConversation(p.key)
	if conv == nil {
		return
	}
	if rep := conv.activeRep.Load(); rep != nil {
		note, body := questionRecord(p.question, answer)
		rep.InsertBlock(card.Block{
			Note: note,
			Body: body,
			Size: "heading-2",
		})
	}
}

// resolveQuestionCard finalizes one resolved question's card exactly once.
// It covers two orderings: card already sent (patch or delete), and card still
// being sent (sendQuestionCard observes resolved and calls this).
func (b *Bridge) resolveQuestionCard(p *pendingQuestion, deleteCard bool) {
	p.mu.Lock()
	messageID := p.cardID
	p.mu.Unlock()
	if messageID == "" {
		return
	}
	if deleteCard {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := b.feishu.DeleteMessage(ctx, messageID); err != nil {
				b.logger.Printf("[%s] delete answered question card failed: %v", p.key, err)
			}
		}()
		return
	}
	if err := b.updateQuestionCard(p, b.buildQuestionCard(p, card.QuestionAnswered, p.finalAnswer, p.finalNote)); err != nil {
		b.logger.Printf("[%s] finalize late question card failed: %v", p.key, err)
	}
}

func (b *Bridge) resolvePending(p *pendingQuestion, answer string, cancelled bool, note string, answeredBy string) bool {
	finalCard, ok := b.resolvePendingWithCard(p, answer, cancelled, note, answeredBy)
	if !ok {
		return false
	}
	if err := b.updateQuestionCard(p, finalCard); err != nil {
		b.logger.Printf("[%s] update question card failed: %v", p.key, err)
	}
	return true
}

func (b *Bridge) cancelPendingForConversation(key, note string) bool {
	p := b.pendingForKey(key)
	if p == nil {
		return false
	}
	return b.resolvePending(p, "", true, note, "")
}

func (b *Bridge) toggleQuestionOption(p *pendingQuestion, oi int) (map[string]any, bool) {
	p.mu.Lock()
	if p.resolved {
		p.mu.Unlock()
		return nil, false
	}
	p.selected[oi] = !p.selected[oi]
	p.mu.Unlock()
	return b.buildQuestionCard(p, card.QuestionOpen, "", ""), true
}

func (b *Bridge) selectedAnswer(p *pendingQuestion) (string, bool) {
	p.mu.Lock()
	if p.resolved {
		p.mu.Unlock()
		return "", false
	}
	indices := make([]int, 0, len(p.selected))
	for index, on := range p.selected {
		if on {
			indices = append(indices, index)
		}
	}
	p.mu.Unlock()
	sort.Ints(indices)
	labels := make([]string, 0, len(indices))
	for _, index := range indices {
		if index >= 0 && index < len(p.question.Options) {
			labels = append(labels, p.question.Options[index].Label)
		}
	}
	return strings.Join(labels, "、"), true
}

// handleQuestionCardAction resolves a card interaction. operatorOpenID is the
// open_id of whoever clicked; it decides whether a bypass approval counts.
func (b *Bridge) handleQuestionCardAction(value map[string]any, operatorOpenID string) *larkcallback.CardActionTriggerResponse {
	qid := stringValue(value["qid"])
	p := b.lookupPending(qid)
	if p == nil {
		return actionToast("该问题已结束。")
	}
	action := stringValue(value["action"])
	switch action {
	case card.ActionAnswer:
		oi, ok := intValue(value["oi"])
		if !ok || oi < 0 || oi >= len(p.question.Options) {
			return actionToast("无效选项。")
		}
		label := p.question.Options[oi].Label
		finalCard, resolved := b.resolvePendingWithCard(p, label, false, "", operatorOpenID)
		if !resolved {
			return actionToast("该问题已结束。")
		}
		return actionCardToast("已选择："+label, finalCard)
	case card.ActionToggle:
		oi, ok := intValue(value["oi"])
		if !ok || oi < 0 || oi >= len(p.question.Options) {
			return actionToast("无效选项。")
		}
		updated, changed := b.toggleQuestionOption(p, oi)
		if !changed {
			return actionToast("该问题已结束。")
		}
		return actionCardToast("已更新选择。", updated)
	case card.ActionSubmit:
		answer, ok := b.selectedAnswer(p)
		if !ok {
			return actionToast("该问题已结束。")
		}
		if answer == "" {
			return actionToast("请先选择至少一项。")
		}
		finalCard, resolved := b.resolvePendingWithCard(p, answer, false, "", operatorOpenID)
		if !resolved {
			return actionToast("该问题已结束。")
		}
		return actionCardToast("已提交："+answer, finalCard)
	case card.ActionCancel:
		finalCard, resolved := b.resolvePendingWithCard(p, "", true, "用户取消", operatorOpenID)
		if !resolved {
			return actionToast("该问题已结束。")
		}
		return actionCardToast("已取消。", finalCard)
	default:
		return &larkcallback.CardActionTriggerResponse{}
	}
}

func actionToast(content string) *larkcallback.CardActionTriggerResponse {
	return &larkcallback.CardActionTriggerResponse{
		Toast: &larkcallback.Toast{Type: "info", Content: content},
	}
}

func actionCardToast(content string, updatedCard map[string]any) *larkcallback.CardActionTriggerResponse {
	resp := actionToast(content)
	if updatedCard != nil {
		resp.Card = &larkcallback.Card{Type: "raw", Data: updatedCard}
	}
	return resp
}

func stringValue(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func intValue(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		return int(n), true
	case int:
		return n, true
	case json.Number:
		i, err := n.Int64()
		return int(i), err == nil
	case string:
		var i int
		if _, err := fmt.Sscanf(n, "%d", &i); err == nil {
			return i, true
		}
	}
	return 0, false
}
