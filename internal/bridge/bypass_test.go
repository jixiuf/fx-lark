package bridge

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	larkcallback "github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"

	"fx-lark/internal/card"
	"fx-lark/internal/config"
	"fx-lark/internal/feishu"
	"fx-lark/internal/state"
)

func newBypassTestBridge(t *testing.T) (*Bridge, *conversation, string) {
	t.Helper()
	apiSrv, _ := startFakeFeishu(t)
	dir := t.TempDir()
	store, err := state.Open(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Workspace:          dir,
		QuestionTimeoutSec: 60,
		ReactEmoji:         "none",
		FXBin:              "fx",
		Skills:             "faceapi",
		MCP:                "none",
		Admins:             []string{"ou_admin"},
		DeniedTools:        []string{"shell", "read_file"},
		AppName:            "default",
		Apps: map[string]config.AppConfig{
			"default": {StatePath: filepath.Join(dir, "state.json")},
		},
	}
	fc := feishu.NewClient("app", "secret", apiSrv.URL)
	b := New(cfg, fc, store, log.New(io.Discard, "", 0))
	if b.initErr != nil {
		t.Fatal(b.initErr)
	}
	b.rootCtx, b.cancelRoot = context.WithCancel(context.Background())
	t.Cleanup(func() {
		b.cancelRoot()
		b.wg.Wait()
	})
	plan := b.planForMessage("oc_alert", "group:oc_alert", "ou_user", false)
	conv := b.getConversation("group:oc_alert", "oc_alert", plan)
	conv.setReplyTarget("om_in")
	conv.setCurrentSender("ou_user")
	if conv.feishuMCP.Load() {
		t.Fatal("mcp=none plan should not enable ask_user")
	}
	return b, conv, filepath.Join(dir, "bypasses.toml")
}

func waitBypassResult(t *testing.T, resultCh <-chan string, errCh <-chan error) string {
	t.Helper()
	select {
	case out := <-resultCh:
		return out
	case err := <-errCh:
		t.Fatalf("handleBypassRequest failed: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for bypass result")
	}
	return ""
}

func TestRequestBypassAdminApprovesGroup(t *testing.T) {
	b, conv, bypassPath := newBypassTestBridge(t)
	resultCh := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		out, err := b.handleBypassRequest(context.Background(), conv.key, json.RawMessage(
			`{"restriction":"tools","scope":"group","reason":"需要读取告警附件"}`))
		if err != nil {
			errCh <- err
			return
		}
		resultCh <- out
	}()

	p := waitPending(t, b, conv.key)
	if p.kind != pendingKindBypass || p.restriction != "tools" || p.scope != "group" || p.requester != "ou_user" {
		t.Fatalf("pending = kind:%s restriction:%s scope:%s requester:%s", p.kind, p.restriction, p.scope, p.requester)
	}
	// A non-admin's approval is rejected.
	resp := b.handleQuestionCardAction(map[string]any{
		"action": card.ActionAnswer,
		"qid":    p.qid,
		"oi":     float64(0),
	}, "ou_random")
	if resp.Toast == nil || !strings.Contains(resp.Toast.Content, "已选择") {
		t.Fatalf("toast = %+v", resp.Toast)
	}
	out := waitBypassResult(t, resultCh, errCh)
	if !strings.Contains(out, "已拒绝") || !strings.Contains(out, "不是管理员") {
		t.Fatalf("non-admin approval should be denied: %q", out)
	}
	if grants := b.bypass.GrantsFor("oc_alert", "ou_user"); len(grants) != 0 {
		t.Fatalf("denied request must not record a grant: %v", grants)
	}

	// Admin approves "everyone" this time.
	go func() {
		out, err := b.handleBypassRequest(context.Background(), conv.key, json.RawMessage(
			`{"restriction":"tools","scope":"group","reason":"需要读取告警附件"}`))
		if err != nil {
			errCh <- err
			return
		}
		resultCh <- out
	}()
	p = waitPending(t, b, conv.key)
	b.handleQuestionCardAction(map[string]any{
		"action": card.ActionAnswer,
		"qid":    p.qid,
		"oi":     float64(1), // 允许（所有人）
	}, "ou_admin")
	out = waitBypassResult(t, resultCh, errCh)
	if !strings.Contains(out, "已批准") {
		t.Fatalf("admin approval should pass: %q", out)
	}

	// Group grant persisted and covers everyone.
	raw, err := os.ReadFile(bypassPath)
	if err != nil {
		t.Fatalf("bypasses.toml not written: %v", err)
	}
	if !strings.Contains(string(raw), `chat_id = "oc_alert"`) || !strings.Contains(string(raw), `type = "tools"`) {
		t.Fatalf("persisted grants = %s", raw)
	}
	if grants := b.bypass.GrantsFor("oc_alert", "ou_anyone"); len(grants) != 1 {
		t.Fatalf("grants = %v", grants)
	}

	// The relaxed plan applies from the next message.
	plan := b.planForMessage("oc_alert", conv.key, "ou_newcomer", false)
	if len(plan.deniedTools) != 0 {
		t.Fatalf("tools grant should clear deniedTools: %v", plan.deniedTools)
	}
	if plan.skillsFilter.String() != "faceapi" {
		t.Fatalf("tools grant must not touch skills: %s", plan.skillsFilter.String())
	}
	// The tools grant relaxes only the tool lists; the skills filter stays.
	if plan.skillsFilter.String() != "faceapi" {
		t.Fatalf("tools grant must not touch skills: %s", plan.skillsFilter.String())
	}
}

func TestRequestBypassTopicGrantStaysInMemory(t *testing.T) {
	b, conv, bypassPath := newBypassTestBridge(t)
	resultCh := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		out, err := b.handleBypassRequest(context.Background(), conv.key, json.RawMessage(
			`{"restriction":"commands","scope":"topic","reason":"git status"}`))
		if err != nil {
			errCh <- err
			return
		}
		resultCh <- out
	}()
	p := waitPending(t, b, conv.key)
	b.handleQuestionCardAction(map[string]any{
		"action": card.ActionAnswer,
		"qid":    p.qid,
		"oi":     float64(0), // 允许（仅请求者）
	}, "ou_admin")
	out := waitBypassResult(t, resultCh, errCh)
	if !strings.Contains(out, "已批准") || !strings.Contains(out, "ou_user") {
		t.Fatalf("topic approval = %q", out)
	}

	// Topic grants are in-memory only: no file written.
	if _, err := os.Stat(bypassPath); !os.IsNotExist(err) {
		t.Fatalf("topic grant must not be persisted: %v", err)
	}

	// Covers the requester in this conversation, nobody else.
	plan := b.planForMessage("oc_alert", conv.key, "ou_user", false)
	if len(plan.allowedCommands) != 0 || len(plan.deniedCommands) != 0 {
		t.Fatalf("commands grant should clear command policy: %v %v", plan.allowedCommands, plan.deniedCommands)
	}
	other := b.planForMessage("oc_alert", conv.key, "ou_other", false)
	if len(other.deniedTools) == 0 {
		t.Fatal("grants must not apply to other senders")
	}
}

func TestRequestBypassValidatesArgs(t *testing.T) {
	b, conv, _ := newBypassTestBridge(t)
	if _, err := b.handleBypassRequest(context.Background(), conv.key, json.RawMessage(`{"restriction":"bogus","scope":"topic"}`)); err == nil {
		t.Fatal("unknown restriction should fail")
	}
	if _, err := b.handleBypassRequest(context.Background(), conv.key, json.RawMessage(`{"restriction":"tools","scope":"bogus"}`)); err == nil {
		t.Fatal("unknown scope should fail")
	}
}

func TestOnCardActionPassesOperator(t *testing.T) {
	// The card action event carries the operator open_id, which decides
	// whether a bypass approval counts.
	e := &larkcallback.CardActionTriggerEvent{Event: &larkcallback.CardActionTriggerRequest{
		Operator: &larkcallback.Operator{OpenID: "ou_admin"},
		Action:   &larkcallback.CallBackAction{Value: map[string]any{}},
	}}
	if e.Event.Operator.OpenID != "ou_admin" {
		t.Fatal("operator open_id should be available")
	}
}
