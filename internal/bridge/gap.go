package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	larkcallback "github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"

	"fx-lark/internal/card"
)

type gapRegistry struct {
	mu     sync.Mutex
	actors map[string]*conversationActor
}

func (b *Bridge) ensureGapRegistry() *gapRegistry {
	b.gapMu.Lock()
	defer b.gapMu.Unlock()
	if b.gaps == nil {
		b.gaps = &gapRegistry{actors: map[string]*conversationActor{}}
	}
	return b.gaps
}

func (b *Bridge) registerGap(qid string, actor *conversationActor) {
	registry := b.ensureGapRegistry()
	registry.mu.Lock()
	registry.actors[qid] = actor
	registry.mu.Unlock()
}

func (b *Bridge) unregisterGap(qid string, actor *conversationActor) {
	registry := b.ensureGapRegistry()
	registry.mu.Lock()
	if registry.actors[qid] == actor {
		delete(registry.actors, qid)
	}
	registry.mu.Unlock()
}

func (b *Bridge) gapActor(qid string) *conversationActor {
	registry := b.ensureGapRegistry()
	registry.mu.Lock()
	actor := registry.actors[qid]
	registry.mu.Unlock()
	return actor
}

func (b *Bridge) sendGapCard(ctx context.Context, replyTo string, state *gapState) (string, error) {
	cardJSON := card.BuildQuestionCard(state.question, state.qid)
	encoded, err := json.Marshal(cardJSON)
	if err != nil {
		return "", fmt.Errorf("encode gap card: %w", err)
	}
	replyCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	messageID, err := b.feishu.Reply(replyCtx, replyTo, "interactive", string(encoded))
	if err != nil {
		return "", fmt.Errorf("send gap card: %w", err)
	}
	return messageID, nil
}

func (b *Bridge) updateGapCard(messageID string, state card.QuestionCardState, qid string) {
	if messageID == "" {
		return
	}
	encoded, err := json.Marshal(card.BuildQuestionCard(state, qid))
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := b.feishu.PatchMessage(ctx, messageID, string(encoded)); err != nil {
		b.logger.Printf("update session gap card failed: %v", err)
	}
}

func (b *Bridge) handleGapCardAction(value map[string]any, operatorOpenID string) *larkcallback.CardActionTriggerResponse {
	qid := stringValue(value["qid"])
	actor := b.gapActor(qid)
	if actor == nil {
		return actionToast("该问题已结束。")
	}
	snapshot := actor.status()
	if operatorOpenID == "" || (operatorOpenID != snapshot.Sender && !b.cfg.IsAdminForChat(actor.conv.chatID, operatorOpenID)) {
		return actionToast("只有发起者或管理员可以选择。")
	}
	action := stringValue(value["action"])
	decision := gapCancel
	answer := ""
	switch action {
	case card.ActionAnswer:
		oi, ok := intValue(value["oi"])
		if !ok || oi < 0 || oi > 1 {
			return actionToast("无效选项。")
		}
		if oi == 0 {
			decision = gapReset
			answer = "开启新会话"
		} else {
			decision = gapContinue
			answer = "继续当前会话"
		}
	case card.ActionCancel:
		decision = gapContinue
		answer = "继续当前会话"
	default:
		return actionToast("无效操作。")
	}
	response := make(chan map[string]any, 1)
	if !actor.answerGap(qid, decision, answer, response) {
		return actionToast("该问题已结束。")
	}
	select {
	case finalCard := <-response:
		return actionCardToast("已选择："+answer, finalCard)
	case <-time.After(2 * time.Second):
		return actionToast("操作处理中，请稍后查看。")
	}
}
