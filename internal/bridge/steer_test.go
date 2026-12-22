package bridge

import (
	"testing"
	"time"

	"fx-lark/internal/feishu"
)

// TestMaySteer locks the privilege rule for steering into a running turn:
// steering runs the text under the RUNNING plan, so it may only happen when
// that plan is no wider than the sender's own. This is the ddlive alarm-topic
// regression: alarm messages run under the plain chat plan, and the admin
// replying inside such a busy turn must steer onto the running card instead
// of opening a new one.
func TestMaySteer(t *testing.T) {
	cases := []struct {
		name         string
		senderCount  int
		runningCount int
		want         bool
	}{
		// 回归场景：管理员回复告警 turn（普通计划带 allowedPaths 限制）。
		{"admin into plain alarm turn", 0, 1, true},
		// 反向必须保持禁止：普通用户 steer 进管理员 turn 是提权。
		{"plain user into admin turn", 1, 0, false},
		// 计划相同（例如普通用户互 Steer、告警消息互 Steer）。
		{"equal plain plans", 1, 1, true},
		// 授予全部 bypass 的发送者与管理员同宽。
		{"fully granted sender into plain turn", 0, 1, true},
		// 部分授权的发送者 steer 进更宽的 turn 仍被拒绝。
		{"partially granted into wider turn", 2, 1, false},
	}
	for _, tc := range cases {
		if got := maySteer(tc.senderCount, tc.runningCount); got != tc.want {
			t.Fatalf("%s: maySteer(%d,%d) = %v, want %v", tc.name, tc.senderCount, tc.runningCount, got, tc.want)
		}
	}
}

// TestSteerRunningTurnNoTurn: without a running fx turn the steer attempt
// must give up at once when no prompt is being prepared, so the message
// falls through to a normal new turn without a pointless wait.
func TestSteerRunningTurnNoTurn(t *testing.T) {
	b, conv, _ := newTestBridge(t)
	conv.setReplyTarget("") // no prompt job in flight

	oldTimeout, oldInterval := steerWaitTimeout, steerWaitInterval
	steerWaitTimeout, steerWaitInterval = 200*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { steerWaitTimeout, steerWaitInterval = oldTimeout, oldInterval })

	msg := &feishu.Message{MessageID: "om_steer", ChatID: "oc_1", ChatType: "p2p", MsgType: "text"}
	start := time.Now()
	if b.steerRunningTurn(conv, msg, "补充信息") {
		t.Fatal("steer must fail without a running turn")
	}
	if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
		t.Fatalf("steer waited %v without a prompt in flight, want immediate fallback", elapsed)
	}
}

// TestSteerRunningTurnWaitsForPrompt: while a prompt job is being prepared
// (replyTarget set, fx turn not yet active) the steer waits for the turn to
// accept input instead of falling through and opening a second card.
func TestSteerRunningTurnWaitsForPrompt(t *testing.T) {
	b, conv, _ := newTestBridge(t)

	oldTimeout, oldInterval := steerWaitTimeout, steerWaitInterval
	steerWaitTimeout, steerWaitInterval = 150*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { steerWaitTimeout, steerWaitInterval = oldTimeout, oldInterval })

	msg := &feishu.Message{MessageID: "om_steer", ChatID: "oc_1", ChatType: "p2p", MsgType: "text"}
	start := time.Now()
	if b.steerRunningTurn(conv, msg, "补充信息") {
		t.Fatal("steer must fail when fx never activates (fake session has no process)")
	}
	if elapsed := time.Since(start); elapsed < 100*time.Millisecond {
		t.Fatalf("steer gave up after %v, want it to wait out the prompt-preparation window", elapsed)
	}
}

// TestSteerNote: the receipt block leads with a heading so it stands out,
// names merged attachments and quotes the text; "[图片]" placeholders and
// attachment-only boilerplate captions are dropped — the images render as
// width-fit img elements instead.
func TestSteerNote(t *testing.T) {
	heading, caption := steerNote("看这个报错 [图片]", 1, []feishu.FileRef{{FileName: "logs.tar.gz"}})
	if heading != "↩️ 收到新消息（图片 1 张、文件 logs.tar.gz），已并入当前处理" || caption != "看这个报错" {
		t.Fatalf("note = %q / %q", heading, caption)
	}
	heading, caption = steerNote("用户发送了一张图片", 1, nil)
	if heading != "↩️ 收到新消息（图片 1 张），已并入当前处理" || caption != "" {
		t.Fatalf("image-only note = %q / %q", heading, caption)
	}
	heading, caption = steerNote("纯文本", 0, nil)
	if heading != "↩️ 收到新消息，已并入当前处理" || caption != "纯文本" {
		t.Fatalf("text-only note = %q / %q", heading, caption)
	}
}
