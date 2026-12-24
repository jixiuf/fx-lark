package bridge

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"fx-lark/internal/caps"
	"fx-lark/internal/card"
	"fx-lark/internal/feishu"
	"fx-lark/internal/reply"
)

// TestMaySteer locks the privilege rule for steering into a running turn:
// steering runs the text under the RUNNING plan, so it may only happen when
// that plan is no wider than the sender's own. This is the ddlive alarm-topic
// regression: alarm messages run under the plain chat plan, and the admin
// replying inside such a busy turn must steer onto the running card instead
// of opening a new one.
func TestMaySteer(t *testing.T) {
	unrestricted := capabilityPlan{mcpFilter: caps.Parse("all"), skillsFilter: caps.Parse("all")} // restrictionCount 0
	paths := capabilityPlan{mcpFilter: caps.Parse("all"), skillsFilter: caps.Parse("all"), allowedPaths: []string{"~/code/"}}
	domains := capabilityPlan{mcpFilter: caps.Parse("all"), skillsFilter: caps.Parse("all"), allowedDomains: []string{"example.com"}}
	if unrestricted.restrictionCount() != 0 || paths.restrictionCount() != 1 || domains.restrictionCount() != 1 {
		t.Fatal("fixture plans must have restriction counts 0/1/1")
	}
	cases := []struct {
		name    string
		sender  capabilityPlan
		running capabilityPlan
		want    bool
	}{
		// 回归场景：管理员回复告警 turn（普通计划带 allowedPaths 限制）。
		{"admin into plain alarm turn", unrestricted, paths, true},
		// 反向必须保持禁止：普通用户 steer 进管理员 turn 是提权。
		{"plain user into admin turn", paths, unrestricted, false},
		// 计划相同（例如普通用户互 Steer、告警消息互 Steer）。
		{"equal plain plans", paths, paths, true},
		// 同为一条限制但类别不同：count 相等不代表同样窄，必须拒绝。
		{"differently shaped plain plans", paths, domains, false},
		{"mcp-none user into admin turn", capabilityPlan{mcpFilter: caps.Parse("none"), skillsFilter: caps.Parse("all")}, unrestricted, false},
		// 授予全部 bypass 的发送者与管理员同宽。
		{"fully granted sender into plain turn", unrestricted, paths, true},
	}
	for _, tc := range cases {
		if got := maySteer(tc.sender, tc.running.Key()); got != tc.want {
			t.Fatalf("%s: maySteer = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestRunSteerNoTurn pins immediate fallback: without an active fx turn no
// request is submitted and the actor can queue the input normally.
func TestRunSteerNoTurn(t *testing.T) {
	b, conv, _ := newTestBridge(t)
	msg := &feishu.Message{MessageID: "om_steer", ChatID: "oc_1", ChatType: "p2p", MsgType: "text"}
	start := time.Now()
	_, submitted, err := b.runSteer(context.Background(), conv, msg, "补充信息")
	if err != nil || submitted {
		t.Fatalf("runSteer = submitted %v, err %v; want not submitted", submitted, err)
	}
	if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
		t.Fatalf("runSteer waited %v without an active turn", elapsed)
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

// TestCrossConvReplyResolvesPending: a reply inside the topic of the message a
// busy conversation is answering resolves that conversation's pending question
// instead of opening a fresh topic session.
func TestCrossConvReplyResolvesPending(t *testing.T) {
	b, conv, fake := newTestBridge(t)
	if err := b.store.BindRoute("oc_1", "message", "om_in", conv.key); err != nil {
		t.Fatal(err)
	}

	raw := json.RawMessage(`{"questions":[{"question":"选择方案？","options":[{"label":"蓝绿"}]}]}`)
	resultCh := make(chan string, 1)
	go func() {
		out, _ := b.handleAskTool(context.Background(), conv.key, raw)
		resultCh <- out
	}()
	waitPending(t, b, conv.key)

	// The reply carries the persisted root binding of the message being answered.
	b.handleMessage(&feishu.Message{
		MessageID: "om_topic_reply", ChatID: "oc_1", ChatType: "p2p",
		SenderOpenID: "ou_1", MsgType: "text", RootID: "om_in",
		Content: `{"text":"蓝绿"}`,
	})
	select {
	case out := <-resultCh:
		if !strings.Contains(out, `"answer":"蓝绿"`) {
			t.Fatalf("result = %s", out)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ask tool did not finish")
	}
	if _, ok := b.convs["p2p:ou_1:thread:om_in"]; ok {
		t.Fatal("cross-conv pending resolution must not create the topic conversation")
	}
	if deleted := waitDelete(t, fake); len(deleted) == 0 {
		t.Fatal("answered question card should be deleted")
	}
}

// TestInsertBlockSwitchesToFullCardUpdates: once a block layout is committed
// CardKit does not register the new trailing element as a push target, so
// text streamed after the block must reach the card through full-card
// updates — never through an element push to "content_2". This is the
// regression behind "the card froze after my reply was merged".
func TestInsertBlockSwitchesToFullCardUpdates(t *testing.T) {
	b, conv, fake := newTestBridge(t)

	rep := reply.New(b.feishu, "om_in", conv.key, "run_block", true, false, t.Logf)
	rep.Start(context.Background())
	t.Cleanup(func() { rep.Finish(context.Background(), "", card.StatusStopped, "") })
	conv.activeRep.Store(rep)
	rep.Append("第一段输出")

	rep.InsertBlock(card.Block{Note: "↩️ 收到新消息，已并入当前处理", Body: "不错", Size: "heading-1"})
	rep.Append("第二段输出")

	// The full-card update eventually carries text streamed AFTER the block.
	deadline := time.Now().Add(2 * time.Second)
	var last string
	for time.Now().Before(deadline) {
		fake.mu.Lock()
		last = fake.kitCard
		fake.mu.Unlock()
		if strings.Contains(last, "第二段输出") && strings.Contains(last, "↩️ 收到新消息") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(last, "第二段输出") {
		t.Fatalf("post-block text never reached the card via full-card update: %q", last)
	}
	if !strings.Contains(last, "↩️ 收到新消息") {
		t.Fatalf("block receipt missing from the full-card update: %q", last)
	}
	// The receipt sits above the text streamed after it.
	if strings.Index(last, "↩️ 收到新消息") > strings.Index(last, "第二段输出") {
		t.Fatalf("block must stay above the text streamed after it: %q", last)
	}
	// No element push may target the trailing element: CardKit rejects it.
	fake.mu.Lock()
	pushes := append([]string(nil), fake.elementPushes...)
	fake.mu.Unlock()
	for _, id := range pushes {
		if id != "content" {
			t.Fatalf("element push targeted %q; after a block only full-card updates may carry text", id)
		}
	}
}
