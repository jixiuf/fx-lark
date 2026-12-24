package bridge

import (
	"context"
	"strings"
	"testing"
	"time"

	"fx-lark/internal/feishu"
)

func waitActorQueued(t *testing.T, actor *conversationActor, want int) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if actor.status().Queued == want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("actor queued = %d, want %d", actor.status().Queued, want)
}

func TestResetBarrierDropsQueuedPrompts(t *testing.T) {
	b, conv, fake := newTestBridge(t)
	actor := newConversationActor(b, conv)
	conv.actor = actor
	actor.active = &activeOperation{
		token: turnToken{ID: 1}, job: job{kind: jobPrompt, msg: &feishu.Message{MessageID: "om_active"}},
		ctx: context.Background(), cancel: func() {},
	}
	actor.phase = phaseRunning
	actor.queue = []job{
		{kind: jobPrompt, msg: &feishu.Message{MessageID: "om_old_1"}},
		{kind: jobPrompt, msg: &feishu.Message{MessageID: "om_old_2"}},
	}
	actor.publishSnapshot()
	b.wg.Add(1)
	go func() { defer b.wg.Done(); actor.run() }()
	t.Cleanup(func() { b.cancelRoot(); b.wg.Wait() })

	reset := job{kind: jobReset, msg: &feishu.Message{MessageID: "om_new"}, plan: b.planForChat(conv.chatID)}
	got := actor.submit(context.Background(), reset)
	if !got.accepted {
		t.Fatalf("reset admission = %+v", got)
	}
	waitActorQueued(t, actor, 1)
	if len(actor.queue) != 1 || actor.queue[0].kind != jobReset {
		t.Fatalf("queue after reset = %+v", actor.queue)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		fake.mu.Lock()
		body := strings.Join(fake.replyBody, "\n")
		fake.mu.Unlock()
		if strings.Contains(body, "已被新会话命令取消") {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("queued prompts were not told that /new cancelled them")
}

func TestStopBarrierDropsGapQueue(t *testing.T) {
	b, conv, _ := newTestBridge(t)
	actor := newConversationActor(b, conv)
	conv.actor = actor
	actor.active = &activeOperation{
		token: turnToken{ID: 1}, job: job{kind: jobPrompt, msg: &feishu.Message{MessageID: "om_active"}},
		ctx: context.Background(), cancel: func() {},
	}
	actor.gap = &gapState{qid: "gap_barrier", token: actor.active.token}
	actor.phase = phaseAwaitingGap
	actor.queue = []job{{kind: jobPrompt, msg: &feishu.Message{MessageID: "om_old"}}}
	b.registerGap("gap_barrier", actor)
	actor.publishSnapshot()
	b.wg.Add(1)
	go func() { defer b.wg.Done(); actor.run() }()
	t.Cleanup(func() { b.cancelRoot(); b.wg.Wait() })

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if !actor.stop(ctx) {
		t.Fatal("stop did not report active/queued work")
	}
	waitActorQueued(t, actor, 0)
	if actor.status().Busy {
		t.Fatal("actor remained busy after stopping gap")
	}
}
