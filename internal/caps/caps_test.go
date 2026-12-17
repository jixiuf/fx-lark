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
