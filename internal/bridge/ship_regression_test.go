package bridge

import (
	"context"
	"strings"
	"testing"
	"time"

	"fx-lark/internal/ask"
	"fx-lark/internal/feishu"
	"fx-lark/internal/fxsession"
)

func TestBarrierDiscardsLateDroppedSteer(t *testing.T) {
	b, conv, _ := newTestBridge(t)
	actor := newConversationActor(b, conv)
	active := &activeOperation{
		token: turnToken{ID: 1}, job: job{kind: jobPrompt, msg: &feishu.Message{MessageID: "om_active"}},
		ctx: context.Background(), cancel: func() {}, steers: 1, operationDone: true, discardSteers: true,
	}
	actor.active = active
	actor.phase = phaseStopping
	actor.handleEvent(actorEvent{
		kind: eventSteerDone, token: active.token,
		job:    job{kind: jobPrompt, msg: &feishu.Message{MessageID: "om_old_steer"}},
		result: fxsession.SteerResult{Delivery: "dropped"},
	})
	if len(actor.queue) != 0 {
		t.Fatalf("late dropped steer re-entered queue: %+v", actor.queue)
	}
}

func TestStoppingActorRejectsLateQuestionRegistration(t *testing.T) {
	b, conv, _ := newTestBridge(t)
	actor := newConversationActor(b, conv)
	conv.actor = actor
	conv.setReplyTarget("om_in")
	actor.phase = phaseStopping
	b.wg.Add(1)
	go func() { defer b.wg.Done(); actor.run() }()
	t.Cleanup(func() { b.cancelRoot(); b.wg.Wait() })

	p := &pendingQuestion{qid: "late", key: conv.key, question: ask.Question{Question: "late"}, kind: pendingKindAsk, selected: map[int]bool{}, ch: make(chan questionOutcome, 1)}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := actor.registerQuestion(ctx, p); err == nil {
		t.Fatal("stopping actor accepted a late question")
	}
	if b.pendingForKey(conv.key) != nil {
		t.Fatal("late question entered pending registry")
	}
}

func TestLateQuestionCardPreservesAnswer(t *testing.T) {
	b, conv, fake := newTestBridge(t)
	p := &pendingQuestion{
		qid: "late_answer", key: conv.key, question: ask.Question{Question: "选择？", Options: []ask.Option{{Label: "A"}}},
		kind: pendingKindAsk, selected: map[int]bool{}, ch: make(chan questionOutcome, 1),
		resolved: true, finalAnswer: "A",
	}
	if err := b.sendQuestionCard(context.Background(), "om_in", p); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	body := cardJSONString(fake.lastCard)
	fake.mu.Unlock()
	if !strings.Contains(body, "回答：** A") || strings.Contains(body, "已取消") {
		t.Fatalf("late card did not preserve answer: %s", body)
	}
}

func TestReplyTextAutoBindsCreatedTopicSurface(t *testing.T) {
	b, _, _ := newTestBridge(t)
	b.botOpenID = "ou_bot"
	msg := &feishu.Message{
		MessageID: "om_command", ChatID: "oc_1", ChatType: "p2p", SenderOpenID: "ou_1",
		Mentions: []feishu.Mention{{OpenID: "ou_bot"}},
	}
	b.replyTextAuto(context.Background(), msg, "已切换")
	if got, ok := b.store.ResolveRoute("oc_1", "message", "om_out_1"); !ok || got != "p2p:ou_1:thread:om_command" {
		t.Fatalf("command reply route = %q, %v", got, ok)
	}
}
