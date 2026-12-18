package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestHelpAndVersion(t *testing.T) {
	cases := []struct {
		args []string
		want []string
	}{
		{[]string{"--help"}, []string{"Commands:", "serve", "list-mcp", "list-skills", "过滤语法", "--lark-appid"}},
		{[]string{}, []string{"Commands:", "serve"}},
		{[]string{"help"}, []string{"Commands:", "list-mcp"}},
		{[]string{"help", "list-mcp"}, []string{"fx-lark list-mcp", "--lark-appid"}},
		{[]string{"serve", "--help"}, []string{"fx-lark serve", "--lark-appid"}},
		{[]string{"list-skills", "--help"}, []string{"fx-lark list-skills", "--lark-appid"}},
		{[]string{"version"}, []string{"fx-lark " + version}},
	}
	for _, tc := range cases {
		var out, errOut bytes.Buffer
		code := run(tc.args, &out, &errOut)
		if code != 0 {
			t.Fatalf("%v: code=%d stderr=%q", tc.args, code, errOut.String())
		}
		for _, want := range tc.want {
			if !strings.Contains(out.String(), want) {
				t.Fatalf("%v: output missing %q:\n%s", tc.args, want, out.String())
			}
		}
	}
}

func TestInitCommand(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	var out, errOut bytes.Buffer
	code := run([]string{"init", "--config", path}, &out, &errOut)
	if code != 0 {
		t.Fatalf("code=%d stderr=%q", code, errOut.String())
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("config not created: %v", err)
	}
	if !strings.Contains(out.String(), path) {
		t.Fatalf("output = %q", out.String())
	}
	// Existing config is not overwritten unless --force.
	out.Reset()
	errOut.Reset()
	code = run([]string{"init", "--config", path}, &out, &errOut)
	if code != 1 || !strings.Contains(errOut.String(), "already exists") {
		t.Fatalf("existing code=%d stderr=%q", code, errOut.String())
	}
	out.Reset()
	errOut.Reset()
	code = run([]string{"init", "--config", path, "--force"}, &out, &errOut)
	if code != 0 {
		t.Fatalf("force code=%d stderr=%q", code, errOut.String())
	}
}

func TestBotInfoCommand(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	content := `
[apps.default]
appId = "cli_bot_a"
appSecret = "sec_a"

[apps.helper]
appId = "cli_bot_b"
appSecret = "sec_b"
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	tokenToApp := make(map[string]string)
	infoCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/tenant_access_token/internal"):
			var body struct {
				AppID string `json:"app_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			token := "tok_" + body.AppID
			tokenToApp[token] = body.AppID
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": token, "expire": 7200})
		case strings.HasSuffix(r.URL.Path, "/bot/v3/info"):
			infoCalls++
			bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			appID := tokenToApp[bearer]
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "bot": map[string]any{"open_id": "ou_bot_of_" + appID}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{}})
		}
	}))
	defer srv.Close()
	t.Setenv("FX_LARK_BASE_URL", srv.URL)
	t.Setenv("FX_LARK_CONFIG", "")

	// Default: only the selected app.
	var out, errOut bytes.Buffer
	code := run([]string{"bot-info", "--config", path}, &out, &errOut)
	if code != 0 {
		t.Fatalf("code=%d stderr=%q", code, errOut.String())
	}
	if !strings.Contains(out.String(), "default\tcli_bot_a\tou_bot_of_cli_bot_a") {
		t.Fatalf("output = %q", out.String())
	}
	if strings.Contains(out.String(), "helper") {
		t.Fatalf("without --all only the selected app should print: %q", out.String())
	}

	// --all: every configured app, sorted.
	out.Reset()
	errOut.Reset()
	code = run([]string{"bot-info", "--config", path, "--all"}, &out, &errOut)
	if code != 0 {
		t.Fatalf("all code=%d stderr=%q", code, errOut.String())
	}
	if !strings.Contains(out.String(), "default\tcli_bot_a\tou_bot_of_cli_bot_a") ||
		!strings.Contains(out.String(), "helper\tcli_bot_b\tou_bot_of_cli_bot_b") {
		t.Fatalf("all output = %q", out.String())
	}
	if infoCalls != 3 { // 1 + 2
		t.Fatalf("info calls = %d", infoCalls)
	}
}

func TestTopicsCommand(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.toml")
	statePath := filepath.Join(dir, "state.json")
	config := `
statePath = "` + statePath + `"

[apps.default]
appId = "cli_test"
appSecret = "sec"
`
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	stateJSON := `{"conversations":{
		"group:oc_g1:thread:om_root1":{"sessionId":"s1","topicRootId":"om_root1","updatedAt":1700000000000},
		"group:oc_g1:thread:om_root2":{"sessionId":"s2","topicRootId":"om_root2","updatedAt":1700000100000},
		"group:oc_g2":{"sessionId":"s3","updatedAt":1700000200000},
		"p2p:ou_x":{"sessionId":"s4","updatedAt":1700000300000}
	}}`
	if err := os.WriteFile(statePath, []byte(stateJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FX_LARK_CONFIG", "")
	t.Setenv("FX_LARK_BASE_URL", "")
	t.Setenv("FX_LARK_APP_ID", "")
	t.Setenv("FX_LARK_APP_SECRET", "")

	var out, errOut bytes.Buffer
	code := run([]string{"topics", "--config", configPath}, &out, &errOut)
	if code != 0 {
		t.Fatalf("code=%d stderr=%q", code, errOut.String())
	}
	if !strings.Contains(out.String(), "话题根 ID") {
		t.Fatalf("output missing header: %q", out.String())
	}
	// Only conversations with a topic root; newest first.
	if !strings.Contains(out.String(), "om_root2\toc_g1\ts2") || !strings.Contains(out.String(), "om_root1\toc_g1\ts1") {
		t.Fatalf("output = %q", out.String())
	}
	if strings.Contains(out.String(), "p2p:ou_x") || strings.Contains(out.String(), "s3\t") {
		t.Fatalf("conversations without topic root must be hidden by default: %q", out.String())
	}
	if strings.Index(out.String(), "om_root2") > strings.Index(out.String(), "om_root1") {
		t.Fatalf("rows must be newest first: %q", out.String())
	}

	// --chat filters by chat id.
	out.Reset()
	code = run([]string{"topics", "--config", configPath, "--chat", "oc_g1"}, &out, &errOut)
	if code != 0 || strings.Count(out.String(), "\n") != 3 {
		t.Fatalf("chat filter code=%d output=%q", code, out.String())
	}

	// --all-conv shows everything.
	out.Reset()
	code = run([]string{"topics", "--config", configPath, "--all-conv"}, &out, &errOut)
	if code != 0 || strings.Count(out.String(), "\n") != 5 {
		t.Fatalf("all-conv code=%d output=%q", code, out.String())
	}
}

func TestChatAgentInjection(t *testing.T) {
	t.Setenv("FX_LARK_CONFIG", "")
	t.Setenv("FX_LARK_APP_ID", "")
	t.Setenv("FX_LARK_APP_SECRET", "")
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	configPath := filepath.Join(dir, "config.toml")
	cfgContent := `
statePath = "` + statePath + `"
admins = ["ou_admin"]
fxBin = "` + filepath.Join(dir, "no-such-fx") + `"

[apps.default]
appId = "cli_test"
appSecret = "sec"
`
	if err := os.WriteFile(configPath, []byte(cfgContent), 0o600); err != nil {
		t.Fatal(err)
	}
	stateJSON := `{"conversations":{"group:oc_g1:thread:om_root9":{"sessionId":"s1","topicRootId":"om_root9","updatedAt":1}}}`
	if err := os.WriteFile(statePath, []byte(stateJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	replies := make([]string, 0)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/tenant_access_token/internal"):
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case strings.HasSuffix(r.URL.Path, "/cardkit/v1/cards") && r.Method == http.MethodPost:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"card_id": "card_1"}})
		case strings.HasSuffix(r.URL.Path, "/reply"):
			replies = append(replies, r.URL.Path)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"message_id": "om_reply"}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{}})
		}
	}))
	defer srv.Close()
	t.Setenv("FX_LARK_BASE_URL", srv.URL)

	var out, errOut bytes.Buffer
	code := run([]string{"chat", "--config", configPath, "--root", "om_root9", "--agent", "--text", "分析刚才的告警"}, &out, &errOut)
	if code != 0 {
		t.Fatalf("code=%d stderr=%q", code, errOut.String())
	}
	if !strings.Contains(out.String(), "已注入话题会话 group:oc_g1:thread:om_root9") ||
		!strings.Contains(out.String(), "处理完成") {
		t.Fatalf("output = %q stderr = %q", out.String(), errOut.String())
	}
	if len(replies) != 2 ||
		!strings.HasSuffix(replies[0], "/im/v1/messages/om_root9/reply") ||
		!strings.HasSuffix(replies[1], "/im/v1/messages/om_reply/reply") {
		t.Fatalf("agent should post the prompt then stream the reply card into the thread: %v", replies)
	}

	// A topic that no conversation is bound to fails clearly.
	out.Reset()
	errOut.Reset()
	code = run([]string{"chat", "--config", configPath, "--root", "om_unbound", "--agent", "--text", "hi"}, &out, &errOut)
	if code != 1 || !strings.Contains(errOut.String(), "未找到绑定话题") {
		t.Fatalf("unbound topic code=%d stderr=%q", code, errOut.String())
	}
}

func TestUnknownCommand(t *testing.T) {
	var out, errOut bytes.Buffer
	code := run([]string{"nope"}, &out, &errOut)
	if code != 2 || !strings.Contains(errOut.String(), "未知命令") {
		t.Fatalf("code=%d stderr=%q", code, errOut.String())
	}
}

func writeChatConfig(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	content := `
admins = ["ou_admin1", "ou_admin2"]

[apps.default]
appId = "cli_test"
appSecret = "sec_test"
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestChatCommandValidation(t *testing.T) {
	t.Setenv("FX_LARK_CONFIG", "")
	cases := []struct {
		name     string
		args     []string
		wantCode int
		wantErr  string
	}{
		{"no target", []string{"chat", "--text", "hi"}, 2, "目标只能指定一个"},
		{"two targets", []string{"chat", "--to", "ou_x", "--admin", "--text", "hi"}, 2, "目标只能指定一个"},
		{"no content", []string{"chat", "--admin"}, 2, "缺少消息内容"},
		{"bad id prefix", []string{"chat", "--config", writeChatConfig(t), "--to", "bad_id", "--text", "hi"}, 2, "--to 需要 ou_ 开头"},
		{"bad root id", []string{"chat", "--config", writeChatConfig(t), "--root", "oc_x", "--text", "hi"}, 1, "--root 需要 om_"},
		{"removed thread alias", []string{"chat", "--config", writeChatConfig(t), "--thread", "om_x", "--text", "hi"}, 2, "flag provided but not defined"},
	}
	for _, tc := range cases {
		var out, errOut bytes.Buffer
		code := run(tc.args, &out, &errOut)
		if code != tc.wantCode || !strings.Contains(errOut.String(), tc.wantErr) {
			t.Fatalf("%s: code=%d stderr=%q", tc.name, code, errOut.String())
		}
	}
}

func TestChatCommandSends(t *testing.T) {
	t.Setenv("FX_LARK_CONFIG", "")
	configPath := writeChatConfig(t)

	var mu sync.Mutex
	sent := make([]map[string]string, 0)
	replies := make([]string, 0)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/tenant_access_token/internal"):
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case r.URL.Query().Get("container_id_type") == "thread":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []any{map[string]any{"message_id": "om_root9", "msg_type": "text"}}}})
		case r.URL.Query().Get("receive_id_type") != "" && strings.HasSuffix(r.URL.Path, "/im/v1/messages"):
			var body struct {
				ReceiveID string `json:"receive_id"`
				MsgType   string `json:"msg_type"`
				Content   string `json:"content"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			sent = append(sent, map[string]string{"receive_id": body.ReceiveID, "content": body.Content})
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"message_id": "om_new"}})
		case strings.HasSuffix(r.URL.Path, "/reply"):
			replies = append(replies, r.URL.Path)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"message_id": "om_reply"}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{}})
		}
	}))
	defer srv.Close()
	t.Setenv("FX_LARK_BASE_URL", srv.URL)

	// --admin fans out to every configured admin as p2p.
	var out, errOut bytes.Buffer
	code := run([]string{"chat", "--config", configPath, "--admin", "--text", "部署完成"}, &out, &errOut)
	if code != 0 {
		t.Fatalf("admin code=%d stderr=%q", code, errOut.String())
	}
	if len(sent) != 2 || sent[0]["receive_id"] != "ou_admin1" || sent[1]["receive_id"] != "ou_admin2" {
		t.Fatalf("sent = %v", sent)
	}
	for _, m := range sent {
		if !strings.Contains(m["content"], "部署完成") {
			t.Fatalf("content = %v", m["content"])
		}
	}
	if !strings.Contains(out.String(), "ou_admin1") || !strings.Contains(out.String(), "om_new") {
		t.Fatalf("output = %q", out.String())
	}

	// --to oc_ sends into the chat; --to ou_ sends p2p.
	sent = nil
	code = run([]string{"chat", "--config", configPath, "--to", "oc_group1", "--text", "群消息"}, &out, &errOut)
	if code != 0 || len(sent) != 1 || sent[0]["receive_id"] != "oc_group1" {
		t.Fatalf("group send code=%d sent=%v stderr=%q", code, sent, errOut.String())
	}

	// At-mentions pass through verbatim inside the text content.
	sent = nil
	code = run([]string{
		"chat", "--config", configPath, "--to", "oc_group1",
		"--text", `<at user_id="ou_someone"></at> 请查看 <at user_id="all"></at>`,
	}, &out, &errOut)
	if code != 0 || len(sent) != 1 {
		t.Fatalf("at send code=%d sent=%v stderr=%q", code, sent, errOut.String())
	}
	var content struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(sent[0]["content"]), &content); err != nil {
		t.Fatalf("content = %v", sent[0]["content"])
	}
	if !strings.Contains(content.Text, `<at user_id="ou_someone"></at>`) ||
		!strings.Contains(content.Text, `<at user_id="all"></at>`) {
		t.Fatalf("at tags must pass through verbatim: %q", content.Text)
	}

	sent = nil
	code = run([]string{"chat", "--config", configPath, "--to", "ou_friend", "--text", "单聊"}, &out, &errOut)
	if code != 0 || len(sent) != 1 || sent[0]["receive_id"] != "ou_friend" {
		t.Fatalf("p2p send code=%d sent=%v stderr=%q", code, sent, errOut.String())
	}

	// --root om_ replies inside the topic rooted at the given message;
	// --root omt_ resolves the thread id to its root first.
	sent = nil
	replies = nil
	code = run([]string{"chat", "--config", configPath, "--root", "om_root", "--text", "话题补充"}, &out, &errOut)
	if code != 0 || len(replies) != 1 || !strings.HasSuffix(replies[0], "/im/v1/messages/om_root/reply") {
		t.Fatalf("thread send code=%d replies=%v stderr=%q", code, replies, errOut.String())
	}
	if !strings.Contains(out.String(), "om_reply") {
		t.Fatalf("thread output = %q", out.String())
	}

	replies = nil
	code = run([]string{"chat", "--config", configPath, "--root", "omt_thread1", "--text", "话题补充"}, &out, &errOut)
	if code != 0 || len(replies) != 1 || !strings.HasSuffix(replies[0], "/im/v1/messages/om_root9/reply") {
		t.Fatalf("omt send code=%d replies=%v stderr=%q", code, replies, errOut.String())
	}
}
