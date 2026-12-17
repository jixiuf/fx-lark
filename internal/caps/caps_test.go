package caps

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFilterParse(t *testing.T) {
	if f := Parse(""); !f.IsAll() {
		t.Fatal("empty should be all")
	}
	if f := Parse("none"); !f.IsNone() {
		t.Fatal("none should be none")
	}
	f := Parse("Feishu, chrome-devtools")
	if !f.Allows("feishu") || !f.Allows("CHROME-DEVTOOLS") || f.Allows("other") {
		t.Fatalf("unexpected allowlist behavior: %s", f.String())
	}
	deny := Parse("all,-chrome-devtools")
	if deny.IsAll() || !deny.Allows("feishu") || deny.Allows("chrome-devtools") {
		t.Fatalf("unexpected denylist behavior: %s", deny.String())
	}
	if !Parse("-chrome-devtools").Allows("feishu") || Parse("-chrome-devtools").Allows("chrome-devtools") {
		t.Fatal("deny-only should start from all")
	}
	if !Parse("actual").AllowsAny("actual", "dir") || !Parse("dir").AllowsAny("actual", "dir") || Parse("other").AllowsAny("actual", "dir") {
		t.Fatal("AllowsAny alias mismatch")
	}
	if !Parse("beta-skill").AllowsAny("beta-skill", "common") {
		t.Fatal("AllowsAny should match frontmatter name")
	}
}

func TestBuildProfileMCP(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".fx"), 0o700); err != nil {
		t.Fatal(err)
	}
	mcpJSON := `{
	  "mcpServers": {
	    "chrome-devtools": {
	      "command": "/usr/bin/node",
	      "args": ["server.js", "--url", "${TEST_URL}"],
	      "env": {"TOKEN": "abc"}
	    },
	    "remote": {
	      "type": "http",
	      "url": "https://example.test/mcp",
	      "headers": {"X-Test": "1"}
	    }
	  }
	}`
	if err := os.WriteFile(filepath.Join(home, ".fx", "mcp.json"), []byte(mcpJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_URL", "http://127.0.0.1:9222")

	all, err := BuildProfileMCP(home, Parse("all"))
	if err != nil || !all.UseProfileAll || len(all.Servers) != 0 {
		t.Fatalf("all: %+v err=%v", all, err)
	}
	none, err := BuildProfileMCP(home, Parse("none"))
	if err != nil || none.UseProfileAll || len(none.Servers) != 0 {
		t.Fatalf("none: %+v err=%v", none, err)
	}

	only, err := BuildProfileMCP(home, Parse("feishu,chrome-devtools"))
	if err != nil {
		t.Fatal(err)
	}
	if only.UseProfileAll || len(only.Servers) != 1 {
		t.Fatalf("selected: %+v", only)
	}
	srv := only.Servers[0]
	if srv["name"] != "chrome-devtools" || srv["command"] != "/usr/bin/node" {
		t.Fatalf("unexpected server: %+v", srv)
	}
	args, _ := json.Marshal(srv["args"])
	if !strings.Contains(string(args), "http://127.0.0.1:9222") {
		t.Fatalf("env expansion missing: %s", args)
	}
	env, _ := json.Marshal(srv["env"])
	if !strings.Contains(string(env), `"name":"TOKEN"`) || !strings.Contains(string(env), `"value":"abc"`) {
		t.Fatalf("env conversion wrong: %s", env)
	}

	deny, err := BuildProfileMCP(home, Parse("all,-chrome-devtools"))
	if err != nil {
		t.Fatal(err)
	}
	if len(deny.Servers) != 1 || deny.Servers[0]["name"] != "remote" {
		t.Fatalf("deny filter: %+v", deny.Servers)
	}
	headers, _ := json.Marshal(deny.Servers[0]["headers"])
	if !strings.Contains(string(headers), `"name":"X-Test"`) {
		t.Fatalf("headers conversion wrong: %s", headers)
	}
}

func writeSkill(t *testing.T, root, dirName, skillName string) {
	t.Helper()
	path := filepath.Join(root, dirName)
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	content := "---\nname: " + skillName + "\ndescription: test\n---\nbody\n"
	if err := os.WriteFile(filepath.Join(path, "SKILL.md"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestBuildShadowHomeFiltersSkills(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".fx"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".fx", "settings.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	writeSkill(t, filepath.Join(home, ".agents", "skills"), "alpha", "alpha")
	writeSkill(t, filepath.Join(home, ".agents", "skills"), "common", "common-golang-library")
	writeSkill(t, filepath.Join(home, ".claude", "skills"), "alpha", "alpha")
	if err := os.WriteFile(filepath.Join(home, ".agents", "other.txt"), []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	shadowDir := filepath.Join(t.TempDir(), "shadow")
	shadow, err := BuildShadowHome(home, shadowDir, Parse("common-golang-library"))
	if err != nil {
		t.Fatal(err)
	}
	if shadow.Dir != shadowDir {
		t.Fatalf("dir = %q", shadow.Dir)
	}
	if _, err := os.Lstat(filepath.Join(shadowDir, ".zshrc")); err != nil {
		t.Fatalf(".zshrc symlink missing: %v", err)
	}
	settingsInfo, err := os.Lstat(filepath.Join(shadowDir, ".fx", "settings.json"))
	if err != nil {
		t.Fatalf(".fx/settings.json missing: %v", err)
	}
	if settingsInfo.Mode()&os.ModeSymlink != 0 {
		t.Fatal(".fx/settings.json must be a regular copied file, not a symlink")
	}
	entries, err := os.ReadDir(filepath.Join(shadowDir, ".agents", "skills"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "common" {
		t.Fatalf("shadow .agents/skills = %v", entries)
	}
	claudeEntries, err := os.ReadDir(filepath.Join(shadowDir, ".claude", "skills"))
	if err != nil {
		t.Fatal(err)
	}
	if len(claudeEntries) != 0 {
		t.Fatalf("shadow .claude/skills should be empty, got %v", claudeEntries)
	}
	if len(shadow.IncludedSkills) != 1 || shadow.IncludedSkills[0] != "common" {
		t.Fatalf("included = %v", shadow.IncludedSkills)
	}
	if len(shadow.OmittedSkills) != 2 {
		t.Fatalf("omitted = %v", shadow.OmittedSkills)
	}
	env := strings.Join(shadow.ExtraEnv, "\n")
	if !strings.Contains(env, "HOME="+shadowDir) || !strings.Contains(env, "FX_SKILL_SYMLINK_AUTHORITIES=") {
		t.Fatalf("extra env = %v", shadow.ExtraEnv)
	}
	if !strings.Contains(env, filepath.Join(home, ".agents", "skills")) {
		t.Fatalf("authorities missing real agents root: %s", env)
	}

	// Denylist mode excludes by frontmatter name.
	denyShadow, err := BuildShadowHome(home, filepath.Join(t.TempDir(), "shadow2"), Parse("all,-common-golang-library"))
	if err != nil {
		t.Fatal(err)
	}
	entries, _ = os.ReadDir(filepath.Join(denyShadow.Dir, ".agents", "skills"))
	if len(entries) != 1 || entries[0].Name() != "alpha" {
		t.Fatalf("deny shadow skills = %v", entries)
	}

	// All leaves the real HOME in use.
	all, err := BuildShadowHome(home, shadowDir+"-all", Parse("all"))
	if err != nil || all.Dir != "" || len(all.ExtraEnv) != 0 {
		t.Fatalf("all filter should not build shadow home: %+v err=%v", all, err)
	}
}
