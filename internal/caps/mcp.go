package caps

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ProfileMCP is how profile MCP servers (~/.fx/mcp.json) are exposed to fx acp.
type ProfileMCP struct {
	// UseProfileAll keeps fx's native profile loading (all profile servers,
	// mods and project servers). It is true only for the "all" filter.
	UseProfileAll bool
	// Servers are explicit ACP mcpServers entries when UseProfileAll is false.
	Servers []map[string]any
	// Notes records skipped or missing entries for logging.
	Notes []string
}

// BuildProfileMCP reads ~/.fx/mcp.json and converts the selected profile
// servers into ACP session/new mcpServers entries. For the unrestricted
// filter it returns UseProfileAll so fx loads its profile natively.
func BuildProfileMCP(realHome string, filter Filter) (ProfileMCP, error) {
	if filter.IsAll() {
		return ProfileMCP{UseProfileAll: true}, nil
	}
	if filter.IsNone() {
		return ProfileMCP{}, nil
	}
	path := filepath.Join(realHome, ".fx", "mcp.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return ProfileMCP{}, nil
		}
		return ProfileMCP{}, fmt.Errorf("read %s: %w", path, err)
	}
	var parsed struct {
		MCPServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return ProfileMCP{}, fmt.Errorf("parse %s: %w", path, err)
	}
	names := make([]string, 0, len(parsed.MCPServers))
	for name := range parsed.MCPServers {
		names = append(names, name)
	}
	sort.Strings(names)
	result := ProfileMCP{}
	for _, name := range names {
		if !filter.Allows(name) {
			continue
		}
		entry, err := convertProfileServer(name, parsed.MCPServers[name])
		if err != nil {
			result.Notes = append(result.Notes, fmt.Sprintf("MCP server %q skipped: %v", name, err))
			continue
		}
		result.Servers = append(result.Servers, entry)
	}
	return result, nil
}

func convertProfileServer(name string, raw json.RawMessage) (map[string]any, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("not an object")
	}
	getString := func(key string) string {
		value, ok := obj[key]
		if !ok {
			return ""
		}
		var s string
		if json.Unmarshal(value, &s) == nil {
			return expandEnv(s)
		}
		return ""
	}
	transport := strings.ToLower(getString("type"))
	url := getString("url")
	if transport == "http" || transport == "sse" || url != "" {
		if transport == "" {
			transport = "http"
		}
		if url == "" {
			return nil, fmt.Errorf("missing url")
		}
		headers, err := parseHeaders(obj["headers"])
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"type":    transport,
			"name":    name,
			"url":     url,
			"headers": headers,
		}, nil
	}

	command := getString("command")
	if command == "" {
		return nil, fmt.Errorf("missing command")
	}
	if !filepath.IsAbs(command) {
		return nil, fmt.Errorf("command must be an absolute path")
	}
	argsRaw, err := parseStringArray(obj["args"])
	if err != nil {
		return nil, err
	}
	args := make([]any, 0, len(argsRaw))
	for _, arg := range argsRaw {
		args = append(args, expandEnv(arg.(string)))
	}
	env, err := parseEnvMap(obj["env"])
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"name":    name,
		"command": command,
		"args":    args,
		"env":     env,
	}, nil
}

func parseStringArray(raw json.RawMessage) ([]any, error) {
	out := []any{}
	if len(raw) == 0 {
		return out, nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("args must be an array of strings")
	}
	for _, item := range list {
		out = append(out, item)
	}
	return out, nil
}

func parseEnvMap(raw json.RawMessage) ([]any, error) {
	out := []any{}
	if len(raw) == 0 {
		return out, nil
	}
	var env map[string]string
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("env must be an object of strings")
	}
	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		out = append(out, map[string]any{"name": key, "value": expandEnv(env[key])})
	}
	return out, nil
}

func parseHeaders(raw json.RawMessage) ([]any, error) {
	out := []any{}
	if len(raw) == 0 {
		return out, nil
	}
	var asMap map[string]string
	if err := json.Unmarshal(raw, &asMap); err == nil {
		keys := make([]string, 0, len(asMap))
		for key := range asMap {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			out = append(out, map[string]any{"name": key, "value": expandEnv(asMap[key])})
		}
		return out, nil
	}
	var asList []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	}
	if err := json.Unmarshal(raw, &asList); err != nil {
		return nil, fmt.Errorf("headers must be an object or name/value list")
	}
	for _, item := range asList {
		out = append(out, map[string]any{"name": item.Name, "value": expandEnv(item.Value)})
	}
	return out, nil
}

func expandEnv(value string) string {
	if value == "" || !strings.Contains(value, "$") {
		return value
	}
	return os.ExpandEnv(value)
}
