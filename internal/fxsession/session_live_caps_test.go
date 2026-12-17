package fxsession

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fx-lark/internal/caps"
	"fx-lark/internal/config"
	"fx-lark/internal/state"
)

// TestLiveSkillsFilter checks that fx only discovers the allowed skills when
// the bridge runs it with the mirrored HOME.
func TestLiveSkillsFilter(t *testing.T) {
	if os.Getenv("FX_LARK_LIVE_TEST") != "1" {
		t.Skip("set FX_LARK_LIVE_TEST=1 to run a live fx model turn")
	}
	fxBin, err := exec.LookPath("fx")
	if err != nil {
		t.Skip("fx binary not in PATH")
	}
	home := config.HomeDir()
	allowed := ""
	for _, root := range []string{
		filepath.Join(home, ".agents", "skills"),
		filepath.Join(home, ".claude", "skills"),
		filepath.Join(home, ".codex", "skills"),
	} {
		if _, err := os.Stat(filepath.Join(root, "dcp")); err == nil {
			allowed = "dcp"
			break
		}
	}
	if allowed == "" {
		t.Skip("no dcp skill installed to filter")
	}
	// Keep the shadow HOME path short: gpg-agent's socket path under
	// $HOME/.gnupg must fit in sockaddr_un.
	shadowDir := filepath.Join("/tmp", fmt.Sprintf("fx-lark-shadow-live-%d", os.Getpid()))
	defer os.RemoveAll(shadowDir)
	shadow, err := caps.BuildShadowHome(home, shadowDir, caps.Parse(allowed))
	if err != nil {
		t.Fatal(err)
	}
	if shadow.Dir == "" {
		t.Fatal("shadow home not built")
	}

	store, err := state.Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	sess := New("p2p:ou_live_skills", t.TempDir(), fxBin, "auto", store, t.Logf, t.Logf)
	sess.MCPURL = ""
	sess.ProfileMCPServers = false
	sess.ExtraEnv = shadow.ExtraEnv
	defer sess.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	var chunks []string
	res, err := sess.Prompt(ctx, "列出你当前可用的 skills 名称（只列名称，不要调用任何工具）。", nil, nil, func(delta string) {
		chunks = append(chunks, delta)
	})
	if err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	reply := strings.Join(chunks, "")
	t.Logf("stopReason=%q reply=%q", res.StopReason, reply)
	if !strings.Contains(strings.ToLower(reply), allowed) {
		t.Fatalf("expected allowed skill %q in reply: %q", allowed, reply)
	}
	for _, blocked := range []string{"cms", "lark-im", "lark-doc"} {
		if strings.Contains(strings.ToLower(reply), blocked) {
			t.Fatalf("blocked skill %q still visible in reply: %q", blocked, reply)
		}
	}
}
