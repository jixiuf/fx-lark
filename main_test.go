package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"fx-lark/internal/config"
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

func TestValidCommand(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	cfgContent := `
mcp = "all"
unknownTop = 1

[apps.default]
appId = "cli_valid"
appSecret = "sec_valid"
unknownApp = "x"

[apps.default.groups.oc_x]
unknownGroup = true
`
	if err := os.WriteFile(path, []byte(cfgContent), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FX_LARK_CONFIG", "")
	t.Setenv("FX_LARK_BASE_URL", "")

	var out, errOut bytes.Buffer
	code := run([]string{"valid", "--config", path}, &out, &errOut)
	if code != 1 {
		t.Fatalf("code=%d stderr=%q", code, errOut.String())
	}
	for _, want := range []string{
		`顶层 "mcp" 不生效（已移除，请写到 [apps.<名称>].mcp）`,
		`apps.default "unknownApp" 不生效`,
		`apps.default.groups.oc_x "unknownGroup" 不生效`,
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("output missing %q: %q", want, out.String())
		}
	}

	// A clean config passes.
	clean := filepath.Join(dir, "clean.toml")
	if err := os.WriteFile(clean, []byte(`
[apps.default]
appId = "cli_valid"
appSecret = "sec_valid"
`), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	code = run([]string{"valid", "--config", clean}, &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), "配置校验通过") {
		t.Fatalf("clean config code=%d output=%q stderr=%q", code, out.String(), errOut.String())
	}

	// A missing config file fails.
	out.Reset()
	code = run([]string{"valid", "--config", filepath.Join(dir, "missing.toml")}, &out, &errOut)
	if code != 1 {
		t.Fatalf("missing config code=%d", code)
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
	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "应用") {
		t.Fatalf("output = %q", out.String())
	}
	row := strings.Fields(lines[1])
	if len(row) != 3 || row[0] != "default" || row[1] != "cli_bot_a" || row[2] != "ou_bot_of_cli_bot_a" {
		t.Fatalf("row = %v", row)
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
	lines = strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("all lines = %d: %q", len(lines), out.String())
	}
	r1 := strings.Fields(lines[1])
	r2 := strings.Fields(lines[2])
	if len(r1) != 3 || r1[0] != "default" || r1[2] != "ou_bot_of_cli_bot_a" {
		t.Fatalf("row1 = %v", r1)
	}
	if len(r2) != 3 || r2[0] != "helper" || r2[1] != "cli_bot_b" || r2[2] != "ou_bot_of_cli_bot_b" {
		t.Fatalf("row2 = %v", r2)
	}
	if infoCalls != 3 { // 1 + 2
		t.Fatalf("info calls = %d", infoCalls)
	}
}

func TestTopicsCommand(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	configPath := filepath.Join(dir, "config.toml")
	statePath := filepath.Join(dir, ".fx-lark", "state.json")
	config := `
[apps.default]
appId = "cli_test"
appSecret = "sec"
`
	if err := os.MkdirAll(filepath.Dir(statePath), 0o700); err != nil {
		t.Fatal(err)
	}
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
	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("lines = %d: %q", len(lines), out.String())
	}
	if !strings.HasPrefix(lines[0], "话题根 ID") {
		t.Fatalf("missing header: %q", lines[0])
	}
	// Only conversations with a topic root; newest first.
	if !strings.HasPrefix(lines[1], "om_root2") || !strings.Contains(lines[1], "oc_g1") ||
		!strings.Contains(lines[1], "s2") {
		t.Fatalf("row1 = %q", lines[1])
	}
	if !strings.HasPrefix(lines[2], "om_root1") || !strings.Contains(lines[2], "oc_g1") ||
		!strings.Contains(lines[2], "s1") {
		t.Fatalf("row2 = %q", lines[2])
	}

	// --chat filters by chat id.
	out.Reset()
	code = run([]string{"topics", "--config", configPath, "--chat", "oc_g1"}, &out, &errOut)
	lines = strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if code != 0 || len(lines) != 3 {
		t.Fatalf("chat filter code=%d output=%q", code, out.String())
	}

	// --all-conv shows everything.
	out.Reset()
	code = run([]string{"topics", "--config", configPath, "--all-conv"}, &out, &errOut)
	lines = strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if code != 0 || len(lines) != 5 {
		t.Fatalf("all-conv code=%d output=%q", code, out.String())
	}
}

func TestChatSendToTopicWithSender(t *testing.T) {
	t.Setenv("FX_LARK_CONFIG", "")
	t.Setenv("FX_LARK_APP_ID", "")
	t.Setenv("FX_LARK_APP_SECRET", "")
	t.Setenv("FX_LARK_USER_TOKEN", "")
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.toml")
	cfgContent := `
[apps.default]
appId = "cli_default_app"
appSecret = "sec_default"

[apps.public]
appId = "cli_public"
appSecret = "sec_public"
`
	if err := os.WriteFile(configPath, []byte(cfgContent), 0o600); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	replies := make([]string, 0)
	auths := make([]string, 0)
	bodies := make([]string, 0)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		auth := r.Header.Get("Authorization")
		switch {
		case strings.HasSuffix(r.URL.Path, "/tenant_access_token/internal"):
			var req struct {
				AppID string `json:"app_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			token := map[string]string{
				"cli_default_app": "tok_default",
				"cli_public":      "tok_public",
			}[req.AppID]
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": token, "expire": 7200})
		case strings.HasSuffix(r.URL.Path, "/bot/v3/info"):
			openID := map[string]string{
				"Bearer tok_default": "ou_bot_default",
				"Bearer tok_public":  "ou_bot_public",
			}[auth]
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "bot": map[string]any{"open_id": openID}})
		case strings.HasSuffix(r.URL.Path, "/reply"):
			replies = append(replies, r.URL.Path)
			auths = append(auths, auth)
			raw, _ := io.ReadAll(r.Body)
			bodies = append(bodies, string(raw))
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"message_id": "om_reply"}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{}})
		}
	}))
	defer srv.Close()
	t.Setenv("FX_LARK_BASE_URL", srv.URL)

	runOK := func(sender, token string) (string, string) {
		t.Helper()
		args := []string{"chat", "--config", configPath, "--root", "om_root9", "--text", "分析刚才的告警"}
		if sender != "" {
			args = append(args, "--sender", sender)
		}
		if token != "" {
			args = append(args, "--token", token)
		}
		var out, errOut bytes.Buffer
		code := run(args, &out, &errOut)
		if code != 0 {
			t.Fatalf("sender=%q token=%q: code=%d stderr=%q", sender, token, code, errOut.String())
		}
		mu.Lock()
		defer mu.Unlock()
		if len(replies) == 0 {
			mu.Unlock()
			t.Fatalf("sender=%q: no reply recorded", sender)
		}
		last := len(replies) - 1
		path, auth, body := replies[last], auths[last], bodies[last]
		if !strings.HasSuffix(path, "/im/v1/messages/om_root9/reply") {
			mu.Unlock()
			t.Fatalf("sender=%q: reply path = %q", sender, path)
		}
		return auth, body
	}

	// App alias: the message goes out as that app's bot via its own tenant
	// token; serve receives it as a bot-sender message.
	auth, body := runOK("public", "")
	if auth != "Bearer tok_public" {
		t.Fatalf("alias sender auth = %q", auth)
	}
	if !strings.Contains(body, "分析刚才的告警") || strings.Contains(body, "【来自") {
		t.Fatalf("content = %q", body)
	}

	// The selected app's own name works too.
	if _, body := runOK("default", ""); !strings.Contains(body, "分析刚才的告警") {
		t.Fatalf("default alias content = %q", body)
	}

	// A bot open_id from bot-info resolves through bot/v3/info.
	auth, _ = runOK("ou_bot_public", "")
	if auth != "Bearer tok_public" {
		t.Fatalf("open_id sender auth = %q", auth)
	}

	// An unknown ou_ sender with a user token sends as that user.
	auth, _ = runOK("ou_human", "ut_1")
	if auth != "Bearer ut_1" {
		t.Fatalf("user token sender auth = %q", auth)
	}

	// Alias + token together is a mistake: the alias already picks a bot.
	var out, errOut bytes.Buffer
	code := run([]string{"chat", "--config", configPath, "--root", "om_root9", "--sender", "public", "--token", "ut_1", "--text", "hi"}, &out, &errOut)
	if code != 2 || !strings.Contains(errOut.String(), "省略 --token") {
		t.Fatalf("alias with token code=%d stderr=%q", code, errOut.String())
	}

	// At-tag user_id may name a configured app; it resolves to that bot's
	// open_id before sending.
	out.Reset()
	errOut.Reset()
	code = run([]string{
		"chat", "--config", configPath, "--root", "om_root9", "--sender", "public",
		"--text", `<at user_id="default"></at> 请查看`,
	}, &out, &errOut)
	if code != 0 {
		t.Fatalf("at-tag alias code=%d stderr=%q", code, errOut.String())
	}
	mu.Lock()
	last := len(replies) - 1
	body = bodies[last]
	mu.Unlock()
	if !strings.Contains(body, "ou_bot_default") || strings.Contains(body, `user_id=\\\"default`) {
		t.Fatalf("at-tag alias not resolved: %q", body)
	}

	// An at-tag naming nothing configured passes through verbatim (it may be
	// an id fx-lark cannot resolve), with a note on stderr.
	out.Reset()
	errOut.Reset()
	code = run([]string{
		"chat", "--config", configPath, "--root", "om_root9",
		"--text", `<at user_id="nope"></at> hi`,
	}, &out, &errOut)
	if code != 0 || !strings.Contains(errOut.String(), "保持原值") {
		t.Fatalf("unknown at-tag app code=%d stderr=%q out=%q", code, errOut.String(), out.String())
	}
	mu.Lock()
	if len(replies) == 0 || !strings.Contains(bodies[len(bodies)-1], "nope") {
		mu.Unlock()
		t.Fatalf("unresolved at-tag should pass through: %v", bodies)
	}
	mu.Unlock()

	// An unknown sender without a token fails with a hint.
	errOut.Reset()
	code = run([]string{"chat", "--config", configPath, "--root", "om_root9", "--sender", "ou_unknown", "--text", "hi"}, &out, &errOut)
	if code != 2 || !strings.Contains(errOut.String(), "未匹配任何已配置应用") {
		t.Fatalf("unknown sender code=%d stderr=%q", code, errOut.String())
	}
}

func TestRenderTable(t *testing.T) {
	header := []string{"话题根 ID", "群/会话", "fx 会话 ID"}
	rows := [][]string{
		{"om_root2", "oc_g1", "s2"},
		{"om_root1", "oc_g1", "s1"},
	}
	out := renderTable(header, rows)
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("lines = %d: %q", len(lines), out)
	}
	// Columns must start at the same terminal position in every data row, and
	// the header must name the columns; no trailing spaces anywhere.
	pos := func(line, sub string) int {
		i := strings.Index(line, sub)
		if i < 0 {
			return -1
		}
		return displayWidth(line[:i])
	}
	col2 := pos(lines[0], "群/会话")
	col3 := pos(lines[0], "fx 会话 ID")
	if col2 < 0 || col3 < 0 {
		t.Fatalf("header missing columns: %q", lines[0])
	}
	for i, row := range rows {
		line := lines[i+1]
		if strings.HasSuffix(line, " ") {
			t.Fatalf("line %d has trailing spaces: %q", i+1, line)
		}
		if got2, got3 := pos(line, row[1]), pos(line, row[2]); got2 != col2 || got3 != col3 {
			t.Fatalf("line %d columns not aligned: %q (want col2=%d col3=%d, got %d/%d)", i+1, line, col2, col3, got2, got3)
		}
	}
}

func TestResolveServeTargets(t *testing.T) {
	t.Setenv("FX_LARK_STATE_PATH", "")
	t.Setenv("FX_LARK_CONFIG", "")
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	path := filepath.Join(dir, "config.toml")
	content := `
fxBin = "` + filepath.Join(dir, "no-such-fx") + `"

[apps.default]
appId = "cli_default"
appSecret = "sec"

[apps.cli]
appId = "cli_cli"
appSecret = "sec"
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	// Default: every configured app, each with its own resolved config.
	targets, err := resolveServeTargets(path, "", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 2 {
		t.Fatalf("targets = %d", len(targets))
	}
	if targets[0].name != "cli" || targets[0].cfg.AppName != "cli" {
		t.Fatalf("target0 = %+v", targets[0])
	}
	if got := targets[0].cfg.StatePathFor("cli"); got != filepath.Join(dir, ".fx-lark", "state-cli.json") {
		t.Fatalf("cli state path = %q", got)
	}
	byName := map[string]serveTarget{}
	for _, tgt := range targets {
		byName[tgt.name] = tgt
	}
	if got := byName["default"].cfg.StatePathFor("default"); got != filepath.Join(dir, ".fx-lark", "state.json") {
		t.Fatalf("default state path = %q", got)
	}

	// --lark-appid serves exactly one app.
	targets, err = resolveServeTargets(path, "cli", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 1 || targets[0].name != "cli" {
		t.Fatalf("single targets = %+v", targets)
	}
}

func TestResolveServeTargetsWithoutDefaultApp(t *testing.T) {
	t.Setenv("FX_LARK_STATE_PATH", "")
	t.Setenv("FX_LARK_CONFIG", "")
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	content := `
[apps.alpha]
appId = "cli_alpha"
appSecret = "sec"

[apps.beta]
appId = "cli_beta"
appSecret = "sec"
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	// A config without a "default" app must still serve every app by name.
	targets, err := resolveServeTargets(path, "", io.Discard)
	if err != nil {
		t.Fatalf("all-apps serve without default app: %v", err)
	}
	if len(targets) != 2 {
		t.Fatalf("targets = %+v", targets)
	}
	if targets[0].name != "alpha" || targets[1].name != "beta" {
		t.Fatalf("targets = %+v", targets)
	}
}

func TestServeLock(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	lock, err := acquireServeLock()
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	lockPath := config.ServeLockPath()
	if raw, err := os.ReadFile(lockPath); err != nil || !strings.Contains(string(raw), strconv.Itoa(os.Getpid())) {
		t.Fatalf("lock file should record the holder pid: raw=%q err=%v", raw, err)
	}
	if _, err := acquireServeLock(); err == nil || !strings.Contains(err.Error(), "另一个 fx-lark serve") {
		t.Fatalf("second acquire should fail: %v", err)
	}

	// The lock is advisory via flock: closing the file releases it, so a
	// crashed holder never leaves a stale lock behind.
	lock.Close()
	again, err := acquireServeLock()
	if err != nil {
		t.Fatalf("re-acquire after release: %v", err)
	}
	again.Close()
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
[apps.default]
appId = "cli_test"
appSecret = "sec_test"
admins = ["ou_admin1", "ou_admin2"]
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
