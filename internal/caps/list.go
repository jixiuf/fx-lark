package caps

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// SkillInfo is one discovered skill directory.
type SkillInfo struct {
	Name      string
	DirName   string
	Root      string
	Path      string
	Workspace bool
}

// GlobalSkillRoots returns the profile-level skill roots fx reads, in the
// order used by the shadow HOME.
func GlobalSkillRoots(home string) []string {
	return []string{
		filepath.Join(home, ".fx", "skills"),
		filepath.Join(home, ".agents", "skills"),
		filepath.Join(home, ".claude", "skills"),
		filepath.Join(home, ".codex", "skills"),
		filepath.Join(home, ".claw", "skills"),
		filepath.Join(home, ".config", "opencode", "skills"),
	}
}

// WorkspaceSkillRoots returns the project-level skill roots fx scans relative
// to a workspace. They are not filtered by the shadow HOME.
func WorkspaceSkillRoots(workspace string) []string {
	return []string{
		filepath.Join(workspace, ".fx", "skills"),
		filepath.Join(workspace, "skills"),
		filepath.Join(workspace, ".opencode", "skills"),
		filepath.Join(workspace, ".codex", "skills"),
		filepath.Join(workspace, ".claude", "skills"),
		filepath.Join(workspace, ".agents", "skills"),
		filepath.Join(workspace, ".claw", "skills"),
	}
}

// DiscoverSkills scans the profile and workspace roots for skill directories.
func DiscoverSkills(home, workspace string) []SkillInfo {
	var out []SkillInfo
	seen := map[string]bool{}
	addRoot := func(root string, workspaceScope bool) {
		if seen[root] {
			return
		}
		seen[root] = true
		entries, err := os.ReadDir(root)
		if err != nil {
			return
		}
		for _, entry := range entries {
			candidate := filepath.Join(root, entry.Name())
			info, err := os.Stat(candidate)
			if err != nil || !info.IsDir() {
				continue
			}
			if !hasSkillFile(candidate) {
				continue
			}
			out = append(out, SkillInfo{
				Name:      readSkillName(candidate, entry.Name()),
				DirName:   entry.Name(),
				Root:      root,
				Path:      candidate,
				Workspace: workspaceScope,
			})
		}
	}
	for _, root := range GlobalSkillRoots(home) {
		addRoot(root, false)
	}
	if workspace != "" {
		for _, root := range WorkspaceSkillRoots(workspace) {
			addRoot(root, true)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		ai, aj := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if ai != aj {
			return ai < aj
		}
		if out[i].Workspace != out[j].Workspace {
			return !out[i].Workspace
		}
		return out[i].Path < out[j].Path
	})
	return out
}

func hasSkillFile(dir string) bool {
	for _, name := range []string{"SKILL.md", "skill.md"} {
		if info, err := os.Stat(filepath.Join(dir, name)); err == nil && info.Mode().IsRegular() {
			return true
		}
	}
	return false
}

// MCPInfo is one discovered MCP server entry.
type MCPInfo struct {
	Name      string
	Source    string // builtin, profile, workspace
	Transport string
	Target    string
	Builtin   bool
}

// ListMCP lists the built-in feishu MCP, profile MCP servers from
// ~/.fx/mcp.json, and project servers from workspace/.mcp.json.
func ListMCP(realHome, workspace string) ([]MCPInfo, []string) {
	out := []MCPInfo{{
		Name:      "feishu",
		Source:    "builtin",
		Transport: "http",
		Target:    "loopback ask_user MCP",
		Builtin:   true,
	}}
	var notes []string
	addFile := func(path, source string) {
		raw, err := os.ReadFile(path)
		if err != nil {
			if !os.IsNotExist(err) {
				notes = append(notes, fmt.Sprintf("%s: %v", path, err))
			}
			return
		}
		var parsed struct {
			MCPServers map[string]json.RawMessage `json:"mcpServers"`
		}
		if err := json.Unmarshal(raw, &parsed); err != nil {
			notes = append(notes, fmt.Sprintf("%s: %v", path, err))
			return
		}
		names := make([]string, 0, len(parsed.MCPServers))
		for name := range parsed.MCPServers {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			info := describeMCPServer(name, parsed.MCPServers[name])
			info.Source = source
			out = append(out, info)
		}
	}
	addFile(filepath.Join(realHome, ".fx", "mcp.json"), "profile")
	if workspace != "" {
		addFile(filepath.Join(workspace, ".mcp.json"), "workspace")
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Builtin != out[j].Builtin {
			return out[i].Builtin
		}
		ai, aj := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if ai != aj {
			return ai < aj
		}
		return out[i].Source < out[j].Source
	})
	return out, notes
}

func describeMCPServer(name string, raw json.RawMessage) MCPInfo {
	info := MCPInfo{Name: name}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return info
	}
	getString := func(key string) string {
		var s string
		if value, ok := obj[key]; ok {
			_ = json.Unmarshal(value, &s)
		}
		return s
	}
	transport := strings.ToLower(getString("type"))
	url := getString("url")
	if transport == "" && url != "" {
		transport = "http"
	}
	if transport == "http" || transport == "sse" || url != "" {
		info.Transport = transport
		info.Target = url
		return info
	}
	info.Transport = "stdio"
	var args []string
	if value, ok := obj["args"]; ok {
		_ = json.Unmarshal(value, &args)
	}
	parts := append([]string{getString("command")}, args...)
	info.Target = strings.TrimSpace(strings.Join(parts, " "))
	return info
}
