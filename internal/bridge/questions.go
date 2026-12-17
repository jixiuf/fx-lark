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
	"fx-lark/internal/card"
	"fx-lark/internal/mcphttp"
)

type questionOutcome struct {
	answer    string
	cancelled bool
}

type pendingQuestion struct {
	qid      string
	key      string
	qi       int
	total    int
	question ask.Question

	cardID string // interactive message id of the question card

	mu       sync.Mutex
	selected map[int]bool
	resolved bool
	ch       chan questionOutcome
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
	replyTo := conv.replyTarget()
	if replyTo == "" {
		return "", fmt.Errorf("no active user message to reply to")
	}

	answers := make([]string, 0, len(args.Questions))
	for i, q := range args.Questions {
		p := &pendingQuestion{
			qid:      mcphttp.RandomToken(),
			key:      key,
			qi:       i,
			total:    len(args.Questions),
			question: q,
			selected: make(map[int]bool),
			ch:       make(chan questionOutcome, 1),
		}
		if err := b.registerPending(p); err != nil {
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
		select {
		case outcome := <-p.ch:
			timer.Stop()
			if outcome.cancelled {
				return ask.CancelSentinel, nil
			}
			answers = append(answers, outcome.answer)
		case <-timer.C:
			b.resolvePending(p, "", true, "等待超时")
			return ask.CancelSentinel, nil
		case <-ctx.Done():
			timer.Stop()
			b.resolvePending(p, "", true, "已取消")
			return "", ctx.Err()
		}
	}
	return ask.EncodeAnswers(args.Questions, answers), nil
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
	p.mu.Unlock()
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
// waiting tool call, and returns the final card. Callers responding to a card
// action return this card directly in the callback response so the Feishu
// client does not redraw the stale card; other callers push it with UpdateCard.
func (b *Bridge) resolvePendingWithCard(p *pendingQuestion, answer string, cancelled bool, note string) (map[string]any, bool) {
	p.mu.Lock()
	if p.resolved {
		p.mu.Unlock()
		return nil, false
	}
	p.resolved = true
	p.mu.Unlock()

	b.unregisterPending(p)
	status := card.QuestionAnswered
	if cancelled {
		status = card.QuestionCancelled
	}
	finalCard := b.buildQuestionCard(p, status, answer, note)
	select {
	case p.ch <- questionOutcome{answer: answer, cancelled: cancelled}:
	default:
	}
	return finalCard, true
}

func (b *Bridge) resolvePending(p *pendingQuestion, answer string, cancelled bool, note string) bool {
	finalCard, ok := b.resolvePendingWithCard(p, answer, cancelled, note)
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
	return b.resolvePending(p, "", true, note)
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

func (b *Bridge) handleQuestionCardAction(value map[string]any) *larkcallback.CardActionTriggerResponse {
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
		finalCard, resolved := b.resolvePendingWithCard(p, label, false, "")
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
		finalCard, resolved := b.resolvePendingWithCard(p, answer, false, "")
		if !resolved {
			return actionToast("该问题已结束。")
		}
		return actionCardToast("已提交："+answer, finalCard)
	case card.ActionCancel:
		finalCard, resolved := b.resolvePendingWithCard(p, "", true, "用户取消")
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
