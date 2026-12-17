package caps

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestListMCP(t *testing.T) {
	home := t.TempDir()
	workspace := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".fx"), 0o700); err != nil {
		t.Fatal(err)
	}
	mcpJSON := `{"mcpServers":{"chrome-devtools":{"command":"/usr/bin/node","args":["srv.js"]},"remote":{"type":"http","url":"https://example.test/mcp"}}}`
	if err := os.WriteFile(filepath.Join(home, ".fx", "mcp.json"), []byte(mcpJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	project := `{"mcpServers":{"proj":{"command":"/bin/echo"}}}`
	if err := os.WriteFile(filepath.Join(workspace, ".mcp.json"), []byte(project), 0o600); err != nil {
		t.Fatal(err)
	}
	servers, notes := ListMCP(home, workspace)
	if len(notes) != 0 {
		t.Fatalf("notes = %v", notes)
	}
	byName := map[string]MCPInfo{}
	for _, server := range servers {
		byName[server.Name] = server
	}
	if !byName["feishu"].Builtin || byName["feishu"].Source != "builtin" {
		t.Fatalf("feishu = %+v", byName["feishu"])
	}
	if got := byName["chrome-devtools"]; got.Source != "profile" || got.Transport != "stdio" || !strings.Contains(got.Target, "srv.js") {
		t.Fatalf("chrome = %+v", got)
	}
	if got := byName["remote"]; got.Source != "profile" || got.Transport != "http" || got.Target != "https://example.test/mcp" {
		t.Fatalf("remote = %+v", got)
	}
	if got := byName["proj"]; got.Source != "workspace" || got.Transport != "stdio" {
		t.Fatalf("project = %+v", got)
	}
}

func TestDiscoverSkills(t *testing.T) {
	home := t.TempDir()
	workspace := t.TempDir()
	globalRoot := filepath.Join(home, ".agents", "skills")
	writeSkill(t, globalRoot, "alpha", "alpha-name")
	writeSkill(t, globalRoot, "beta", "beta")
	// A directory without SKILL.md is not a skill.
	if err := os.MkdirAll(filepath.Join(globalRoot, "not-a-skill"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeSkill(t, filepath.Join(workspace, ".claude", "skills"), "proj-skill", "proj-skill")

	skills := DiscoverSkills(home, workspace)
	if len(skills) != 3 {
		t.Fatalf("skills = %+v", skills)
	}
	byDir := map[string]SkillInfo{}
	for _, skill := range skills {
		byDir[skill.DirName] = skill
	}
	if got := byDir["alpha"]; got.Name != "alpha-name" || got.Workspace {
		t.Fatalf("alpha = %+v", got)
	}
	if got := byDir["proj-skill"]; !got.Workspace {
		t.Fatalf("proj-skill = %+v", got)
	}
	if _, ok := byDir["not-a-skill"]; ok {
		t.Fatal("directory without SKILL.md should be skipped")
	}
}
