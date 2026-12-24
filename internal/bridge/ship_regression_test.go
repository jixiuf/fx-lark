package bridge

import (
	"context"
	"strings"
	"testing"
	"time"

	"fx-lark/internal/ask"
	"fx-lark/internal/card"
	"fx-lark/internal/feishu"
	"fx-lark/internal/fxsession"
	"fx-lark/internal/reply"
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

// TestStaleDroppedSteerRequeues: the production loss regression. fx reports a
// steer dropped when its turn ended before absorbing it; that response arrives
// after the actor has already started the NEXT turn, so the steer's stale token
// must still requeue the message instead of silently dropping it.
func TestStaleDroppedSteerRequeues(t *testing.T) {
	b, conv, _ := newTestBridge(t)
	actor := newConversationActor(b, conv)
	conv.actor = actor
	next := &activeOperation{
		token: turnToken{ID: 2}, job: job{kind: jobPrompt, msg: &feishu.Message{MessageID: "om_next_turn"}},
		ctx: context.Background(), cancel: func() {},
	}
	actor.active = next
	actor.phase = phaseRunning
	actor.publishSnapshot()
	b.wg.Add(1)
	go func() { defer b.wg.Done(); actor.run() }()
	t.Cleanup(func() { b.cancelRoot(); b.wg.Wait() })

	// A steer belonging to the previous turn (token ID 1) reports "dropped".
	actor.emit(actorEvent{
		kind: eventSteerDone, token: turnToken{ID: 1},
		job:    job{kind: jobPrompt, msg: &feishu.Message{MessageID: "om_lost_why"}},
		result: fxsession.SteerResult{Delivery: "dropped"},
	})
	deadline := time.Now().Add(time.Second)
	for {
		if actor.status().Queued > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("stale dropped steer was not requeued")
		}
		time.Sleep(time.Millisecond)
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

// TestCancelledPendingQuestionCardIsKeptNotDeleted: cancelling a question that
// already has a card must patch it to the cancelled state, never delete it —
// the card carries no answer to merge and a deleted card leaves the user
// without any record of the cancelled prompt.
func TestCancelledPendingQuestionCardIsKeptNotDeleted(t *testing.T) {
	b, _, fake := newTestBridge(t)
	p := &pendingQuestion{
		qid: "cancel_card", key: "p2p:ou_1",
		question: ask.Question{Question: "选择？", Options: []ask.Option{{Label: "A"}}},
		kind:     pendingKindAsk, selected: map[int]bool{}, ch: make(chan questionOutcome, 1),
	}
	if err := b.sendQuestionCard(context.Background(), "om_in", p); err != nil {
		t.Fatal(err)
	}
	if !b.resolvePending(p, "", true, "已停止", "") {
		t.Fatal("resolvePending failed")
	}
	deadline := time.Now().Add(time.Second)
	for {
		fake.mu.Lock()
		body := cardJSONString(fake.lastCard)
		deleted := append([]string(nil), fake.deletes...)
		fake.mu.Unlock()
		if len(deleted) > 0 {
			t.Fatalf("cancelled card was deleted: %v", deleted)
		}
		if strings.Contains(body, "已取消") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("cancelled card was not patched: %s", body)
		}
		time.Sleep(time.Millisecond)
	}
}

// TestAnsweredPendingQuestionCardIsDeleted: answering a question that already
// has a card must delete it after merging the Q&A into the streaming card.
func TestAnsweredPendingQuestionCardIsDeleted(t *testing.T) {
	b, conv, fake := newTestBridge(t)
	rep := reply.New(b.feishu, "om_in", conv.key, "run_del", true, false, t.Logf)
	rep.Start(context.Background())
	t.Cleanup(func() { rep.Finish(context.Background(), "", card.StatusStopped, "") })
	conv.activeRep.Store(rep)

	p := &pendingQuestion{
		qid: "answer_card", key: conv.key,
		question: ask.Question{Question: "选择？", Options: []ask.Option{{Label: "A"}}},
		kind:     pendingKindAsk, selected: map[int]bool{}, ch: make(chan questionOutcome, 1),
	}
	if err := b.sendQuestionCard(context.Background(), "om_in", p); err != nil {
		t.Fatal(err)
	}
	if !b.resolvePending(p, "A", false, "", "ou_1") {
		t.Fatal("resolvePending failed")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		fake.mu.Lock()
		deleted := append([]string(nil), fake.deletes...)
		fake.mu.Unlock()
		if len(deleted) > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("answered card was not deleted")
		}
		time.Sleep(time.Millisecond)
	}
}
