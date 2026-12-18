package bridge

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"fx-lark/internal/config"
	"fx-lark/internal/skillhook"
	"fx-lark/internal/state"
)

func TestAdminPlanSelection(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{
		MCP:             "all",
		Skills:          "all",
		PermissionMode:  "auto",
		GroupPolicy:     "mention",
		Admins:          []string{"ou_owner"},
		AllowedCommands: []string{"git *"},
		AllowedTools:    []string{"read_file"},
		GroupOverrides: map[string]config.GroupConfig{
			"oc_strict": {
				Skills:       "faceapi",
				MCP:          "none",
				DeniedTools:  []string{"shell"},
				Admins:       []string{}, // 群级清空：该群管理员不绕过
				SystemPrompt: "strict",
			},
			"oc_delegated": {
				Skills: "faceapi",
				Admins: []string{"ou_deputy"},
			},
		},
	}
	b := New(cfg, nil, nil, nil)
	if b.initErr != nil {
		t.Fatal(b.initErr)
	}

	if cfg.IsAdminForChat("oc_strict", "ou_owner") {
		t.Fatal("ou_owner should not be admin in oc_strict (cleared)")
	}
	if !cfg.IsAdminForChat("oc_other", "ou_owner") {
		t.Fatal("ou_owner should be admin elsewhere")
	}
	if !cfg.IsAdminForChat("oc_delegated", "ou_deputy") {
		t.Fatal("ou_deputy should be admin in oc_delegated")
	}
	if cfg.IsAdminForChat("oc_delegated", "ou_owner") {
		t.Fatal("group admins override the app/global list")
	}
	if cfg.IsAdminForChat("oc_other", "ou_intruder") {
		t.Fatal("unknown sender must not be admin")
	}

	strict := b.planForSender("oc_strict", cfg.IsAdminForChat("oc_strict", "ou_owner"))
	if strict.skillsFilter.String() != "faceapi" {
		t.Fatalf("strict plan skills = %s", strict.skillsFilter.String())
	}
	if !strict.mcpFilter.IsNone() {
		t.Fatalf("strict plan mcp = %s", strict.mcpFilter.String())
	}

	admin := b.planForSender("oc_strict", cfg.IsAdminForChat("oc_other", "ou_owner"))
	if !admin.skillsFilter.IsAll() || !admin.mcpFilter.IsAll() {
		t.Fatalf("admin plan = mcp:%s skills:%s", admin.mcpFilter.String(), admin.skillsFilter.String())
	}
	if len(admin.policy().Env()) != 0 {
		t.Fatalf("admin plan must carry no policy env: %v", admin.policy().Env())
	}
	if !admin.profileMCP.UseProfileAll {
		t.Fatal("admin plan should load profile MCP servers natively")
	}

	restricted := b.planForSender("oc_other", false)
	if got := restricted.policy().Env(); len(got) == 0 {
		t.Fatal("restricted plan should carry policy env")
	}
}

func TestApplyCapabilitiesSwitchesSession(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	workspace := t.TempDir()
	cfg := &config.Config{
		Workspace:          workspace,
		QuestionTimeoutSec: 60,
		ReactEmoji:         "none",
		FXBin:              "fx",
		Skills:             "faceapi",
		MCP:                "all",
		Admins:             []string{"ou_owner"},
		AllowedCommands:    []string{"git *"},
	}
	b := New(cfg, nil, nil, nil)
	if b.initErr != nil {
		t.Fatal(b.initErr)
	}
	store, err := state.Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	b.store = store
	b.rootCtx, b.cancelRoot = context.WithCancel(context.Background())
	defer func() {
		b.cancelRoot()
		b.wg.Wait()
	}()
	conv := b.getConversation("p2p:ou_owner", "oc_chat", b.planForChat("oc_chat"))
	if conv.admin.Load() {
		t.Fatal("conversation created without admin should be restricted")
	}
	if cur, _ := conv.planKey.Load().(string); cur != b.planForChat("oc_chat").Key() {
		t.Fatalf("planKey = %q", cur)
	}
	sess := conv.sess
	if len(sess.ExtraEnv) == 0 {
		t.Fatal("restricted session should carry hook env")
	}
	if !conv.feishuMCP.Load() {
		t.Fatal("loopback MCP should stay attached for ask_user")
	}

	// Switch to admin: policy env cleared, workspace kept, fx context kept
	// (widening).
	b.applyCapabilities(conv, b.adminPlan)
	if !conv.admin.Load() {
		t.Fatal("conversation should be admin after switch")
	}
	if len(sess.ExtraEnv) != 0 {
		t.Fatalf("admin session should have no policy env: %v", sess.ExtraEnv)
	}
	if !sess.ProfileMCPServers {
		t.Fatal("admin session should use profile MCP servers")
	}
	if sess.Workspace != workspace {
		t.Fatalf("workspace should be preserved: %q", sess.Workspace)
	}

	// Switch back: restrictions return.
	b.applyCapabilities(conv, b.planForChat("oc_chat"))
	if conv.admin.Load() {
		t.Fatal("conversation should be restricted after switch back")
	}
	env := strings.Join(sess.ExtraEnv, "\n")
	if len(sess.ExtraEnv) == 0 {
		t.Fatal("restricted session should carry hook env again")
	}
	if !strings.Contains(env, skillhook.EnvFilter+"=faceapi") {
		t.Fatalf("restricted session env missing skills filter: %v", sess.ExtraEnv)
	}
	if !strings.Contains(env, skillhook.EnvAllowedCommands) {
		t.Fatalf("restricted session env missing command policy: %v", sess.ExtraEnv)
	}
}
