package bridge

import (
	"testing"

	"fx-lark/internal/caps"
)

func TestCapabilityFingerprintCoversSessionSetup(t *testing.T) {
	b, _, _ := newTestBridge(t)
	base := capabilityPlan{mcpFilter: caps.Parse("all"), skillsFilter: caps.Parse("all")}
	first := b.capabilityFingerprint("oc_1", base)

	b.cfg.AppSystemPrompt = "changed system prompt"
	if got := b.capabilityFingerprint("oc_1", base); got == first {
		t.Fatal("system prompt change did not alter capability fingerprint")
	}

	b.cfg.AppSystemPrompt = ""
	withServer := base
	withServer.profileMCP.Servers = []map[string]any{{"name": "one", "command": "a"}}
	one := b.capabilityFingerprint("oc_1", withServer)
	withServer.profileMCP.Servers = []map[string]any{{"name": "two", "command": "b"}}
	if got := b.capabilityFingerprint("oc_1", withServer); got == one {
		t.Fatal("MCP definition change did not alter capability fingerprint")
	}
}
