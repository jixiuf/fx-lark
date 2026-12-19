package skillhook

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"fx-lark/internal/config"
)

// Policy is the per-chat capability policy enforced by the PreToolUse hook.
type Policy struct {
	AllowedCommands []string
	DeniedCommands  []string
	AllowedTools    []string
	DeniedTools     []string
	AllowedPaths    []string
	DeniedPaths     []string
	WritePaths      []string
	AllowedDomains  []string
	DeniedDomains   []string
}

// PolicyEnv holds the encoded policy lists passed to the hook through the
// environment of the fx acp process.
type PolicyEnv struct {
	AllowedCommands string
	DeniedCommands  string
	AllowedTools    string
	DeniedTools     string
	AllowedPaths    string
	DeniedPaths     string
	WritePaths      string
	AllowedDomains  string
	DeniedDomains   string
}

type parsedPolicy struct {
	allowedCommands []string
	deniedCommands  []string
	allowedTools    []string
	deniedTools     []string
	allowedPaths    []string
	deniedPaths     []string
	writePaths      []string
	allowedDomains  []string
	deniedDomains   []string
}

func (p Policy) Env() []string {
	encode := func(values []string) string {
		if len(values) == 0 {
			return ""
		}
		raw, err := json.Marshal(values)
		if err != nil {
			return ""
		}
		return string(raw)
	}
	entries := []struct {
		key    string
		values []string
	}{
		{EnvAllowedCommands, p.AllowedCommands},
		{EnvDeniedCommands, p.DeniedCommands},
		{EnvAllowedTools, p.AllowedTools},
		{EnvDeniedTools, p.DeniedTools},
		{EnvAllowedPaths, p.AllowedPaths},
		{EnvDeniedPaths, p.DeniedPaths},
		{EnvWritePaths, p.WritePaths},
		{EnvAllowedDomains, p.AllowedDomains},
		{EnvDeniedDomains, p.DeniedDomains},
	}
	var out []string
	for _, entry := range entries {
		if encoded := encode(entry.values); encoded != "" {
			out = append(out, entry.key+"="+encoded)
		}
	}
	return out
}

func parsePolicy(env PolicyEnv) (parsedPolicy, error) {
	var p parsedPolicy
	parse := func(field, raw string, target *[]string) error {
		list, err := parseStringList(raw)
		if err != nil {
			return fmt.Errorf("invalid %s: %w", field, err)
		}
		*target = list
		return nil
	}
	for _, item := range []struct {
		field  string
		raw    string
		target *[]string
	}{
		{"allowedCommands", env.AllowedCommands, &p.allowedCommands},
		{"deniedCommands", env.DeniedCommands, &p.deniedCommands},
		{"allowedTools", env.AllowedTools, &p.allowedTools},
		{"deniedTools", env.DeniedTools, &p.deniedTools},
		{"allowedPaths", env.AllowedPaths, &p.allowedPaths},
		{"deniedPaths", env.DeniedPaths, &p.deniedPaths},
		{"writePaths", env.WritePaths, &p.writePaths},
		{"allowedDomains", env.AllowedDomains, &p.allowedDomains},
		{"deniedDomains", env.DeniedDomains, &p.deniedDomains},
	} {
		if err := parse(item.field, item.raw, item.target); err != nil {
			return parsedPolicy{}, err
		}
	}
	return p, nil
}

func parseStringList(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var values []string
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" {
			out = append(out, value)
		}
	}
	return out, nil
}

func (p parsedPolicy) active() bool {
	return len(p.allowedCommands) > 0 || len(p.deniedCommands) > 0 ||
		len(p.allowedTools) > 0 || len(p.deniedTools) > 0 ||
		len(p.allowedPaths) > 0 || len(p.deniedPaths) > 0 || len(p.writePaths) > 0 ||
		len(p.allowedDomains) > 0 || len(p.deniedDomains) > 0
}

func (p parsedPolicy) hasPathPolicy() bool {
	return len(p.allowedPaths) > 0 || len(p.deniedPaths) > 0 || len(p.writePaths) > 0
}

func (p parsedPolicy) hasDomainPolicy() bool {
	return len(p.allowedDomains) > 0 || len(p.deniedDomains) > 0
}

func toolAliases(tool string) []string {
	switch tool {
	case "shell":
		return []string{"shell", "bash"}
	case "read_file":
		return []string{"read_file", "read"}
	case "write_file":
		return []string{"write_file", "write"}
	case "edit_file":
		return []string{"edit_file", "edit", "multiedit"}
	case "glob_files":
		return []string{"glob_files", "glob"}
	case "grep_files":
		return []string{"grep_files", "grep"}
	case "web_fetch":
		return []string{"web_fetch", "webfetch"}
	case "web_search":
		return []string{"web_search", "websearch"}
	case "subagent":
		return []string{"subagent", "task", "agent"}
	default:
		if tool == "" {
			return nil
		}
		return []string{tool}
	}
}

func matchPatternList(patterns, candidates []string) (string, bool) {
	for _, pattern := range patterns {
		lowerPattern := strings.ToLower(strings.TrimSpace(pattern))
		if lowerPattern == "" {
			continue
		}
		for _, candidate := range candidates {
			if WildcardMatch(lowerPattern, strings.ToLower(strings.TrimSpace(candidate))) {
				return pattern, true
			}
		}
	}
	return "", false
}

func checkToolPolicy(p parsedPolicy, tool string) (bool, string) {
	if len(p.allowedTools) == 0 && len(p.deniedTools) == 0 {
		return true, ""
	}
	candidates := toolAliases(strings.ToLower(strings.TrimSpace(tool)))
	if pattern, denied := matchPatternList(p.deniedTools, candidates); denied {
		return false, fmt.Sprintf("工具策略禁止工具 %s（deniedTools 匹配: %s）", tool, pattern)
	}
	if len(p.allowedTools) > 0 {
		if _, allowed := matchPatternList(p.allowedTools, candidates); !allowed {
			return false, fmt.Sprintf("工具策略不允许工具 %s（当前 allowedTools: %s）", tool, strings.Join(p.allowedTools, ", "))
		}
	}
	return true, ""
}

func resolveExistingPrefix(path string) string {
	path = filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	parent := filepath.Dir(path)
	if parent == path {
		return path
	}
	return filepath.Join(resolveExistingPrefix(parent), filepath.Base(path))
}

func resolvePolicyPath(raw, base, workspace string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = "."
	}
	if raw == "~" {
		raw = config.HomeDir()
	} else if strings.HasPrefix(raw, "~/") {
		raw = filepath.Join(config.HomeDir(), raw[2:])
	}
	if !filepath.IsAbs(raw) {
		anchor := base
		if anchor == "" {
			anchor = workspace
		}
		if anchor != "" {
			raw = filepath.Join(anchor, raw)
		}
	}
	return resolveExistingPrefix(raw)
}

func pathInAny(candidate string, rules []string, workspace string) bool {
	for _, rule := range rules {
		resolved := resolvePolicyPath(rule, workspace, workspace)
		if withinDir(candidate, resolved) {
			return true
		}
	}
	return false
}

func checkResolvedPathPolicy(p parsedPolicy, workspace, candidate string, write bool) (bool, string) {
	if !p.hasPathPolicy() {
		return true, ""
	}
	for _, rule := range p.deniedPaths {
		resolved := resolvePolicyPath(rule, workspace, workspace)
		if withinDir(candidate, resolved) {
			return false, fmt.Sprintf("路径策略禁止访问 %s（deniedPaths 匹配: %s）", candidate, rule)
		}
	}
	if len(p.allowedPaths) > 0 && !pathInAny(candidate, p.allowedPaths, workspace) {
		return false, fmt.Sprintf("路径策略不允许访问 %s（当前 allowedPaths: %s）", candidate, strings.Join(p.allowedPaths, ", "))
	}
	if write && len(p.writePaths) > 0 && !pathInAny(candidate, p.writePaths, workspace) {
		return false, fmt.Sprintf("路径策略不允许写入 %s（当前 writePaths: %s）", candidate, strings.Join(p.writePaths, ", "))
	}
	return true, ""
}

func checkPathPolicy(p parsedPolicy, workspace, rawPath string, write bool) (bool, string) {
	if !p.hasPathPolicy() {
		return true, ""
	}
	if strings.TrimSpace(rawPath) == "" {
		rawPath = "."
	}
	candidate := resolvePolicyPath(rawPath, workspace, workspace)
	return checkResolvedPathPolicy(p, workspace, candidate, write)
}

func checkToolPaths(p parsedPolicy, tool string, args toolInput, workspace string) (bool, string) {
	if !p.hasPathPolicy() {
		return true, ""
	}
	switch tool {
	case "read_file":
		return checkPathPolicy(p, workspace, args.Path, false)
	case "write_file", "edit_file":
		return checkPathPolicy(p, workspace, args.Path, true)
	case "grep_files", "glob_files":
		if ok, reason := checkPathPolicy(p, workspace, args.Path, false); !ok {
			return false, reason
		}
		raw := args.Path
		if strings.TrimSpace(raw) == "" {
			raw = "."
		}
		candidate := resolvePolicyPath(raw, workspace, workspace)
		for _, rule := range p.deniedPaths {
			resolved := resolvePolicyPath(rule, workspace, workspace)
			if withinDir(resolved, candidate) {
				return false, fmt.Sprintf("路径策略禁止搜索包含 %s 的目录（deniedPaths 匹配: %s）", resolved, rule)
			}
		}
		// A glob whose pattern climbs out with ".." could reach outside the
		// declared search root.
		for _, pattern := range []string{args.Pattern, args.Include} {
			if globEscapesPath(pattern) {
				return false, fmt.Sprintf("路径策略禁止 glob 模式包含 .. 逃逸（pattern: %s）", pattern)
			}
		}
		return true, ""
	case "vision":
		for _, path := range args.Paths {
			if ok, reason := checkPathPolicy(p, workspace, path, false); !ok {
				return false, reason
			}
		}
	case "shell":
		return checkShellPathPolicy(p, workspace, args)
	}
	return true, ""
}

// globEscapesPath reports whether a glob pattern climbs above its search root
// with a ".." path segment.
func globEscapesPath(pattern string) bool {
	if strings.TrimSpace(pattern) == "" {
		return false
	}
	for _, segment := range strings.Split(filepath.ToSlash(pattern), "/") {
		if segment == ".." {
			return true
		}
	}
	return false
}

func hasShellVariable(command string) bool {
	inSingle := false
	for i := 0; i < len(command); i++ {
		c := command[i]
		if c == '\\' && !inSingle && i+1 < len(command) {
			i++
			continue
		}
		if c == '\'' {
			inSingle = !inSingle
			continue
		}
		if inSingle {
			continue
		}
		if c == '`' || c == '$' {
			return true
		}
	}
	return false
}

func shellTokens(command string) []string {
	var out []string
	var cur strings.Builder
	inSingle, inDouble := false, false
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	flushSep := func(c byte) bool {
		return c == ';' || c == '\n' || c == '\r' || c == '|' || c == '&' ||
			c == '(' || c == ')' || c == '<' || c == '>'
	}
	for i := 0; i < len(command); i++ {
		c := command[i]
		if c == '\\' && !inSingle && i+1 < len(command) {
			cur.WriteByte(command[i+1])
			i++
			continue
		}
		if c == '\'' && !inDouble {
			inSingle = !inSingle
			continue
		}
		if c == '"' && !inSingle {
			inDouble = !inDouble
			continue
		}
		if !inSingle && !inDouble && flushSep(c) {
			flush()
			continue
		}
		if inSingle || inDouble {
			cur.WriteByte(c)
			continue
		}
		if c == ' ' || c == '\t' {
			flush()
			continue
		}
		cur.WriteByte(c)
	}
	flush()
	return out
}

func shellTokenPathRef(token, cwd string) string {
	token = strings.TrimSpace(token)
	if token == "" {
		return ""
	}
	lower := strings.ToLower(token)
	if strings.HasPrefix(lower, "file://") {
		token = token[len("file://"):]
	} else if strings.Contains(token, "://") {
		return ""
	}
	// Options may embed their value: --output=/etc/x or -o/etc/x. A long
	// option without "=" takes its value as a separate token, and bare flags
	// name no path.
	if strings.HasPrefix(token, "--") {
		idx := strings.Index(token, "=")
		if idx < 0 {
			return ""
		}
		token = token[idx+1:]
	} else if strings.HasPrefix(token, "-") {
		if len(token) >= 3 && token[1] != '-' && token[2] == '/' {
			token = token[2:]
		} else {
			return ""
		}
	}
	if idx := strings.Index(token, "="); idx >= 0 && !strings.HasPrefix(token, "/") {
		token = token[idx+1:]
	}
	if strings.HasPrefix(token, "@") {
		token = token[1:]
	}
	if token == "" || strings.ContainsAny(token, "$`") {
		return ""
	}
	pathLike := strings.HasPrefix(token, "/") || strings.HasPrefix(token, "~/") ||
		strings.HasPrefix(token, "./") || strings.HasPrefix(token, "../") ||
		token == "." || token == ".." || strings.Contains(token, "/")
	if !pathLike {
		// A bare word is a path only when it exists relative to the command's
		// cwd, so `cd secrets && cat token` is caught while `git status` is not.
		if cwd == "" {
			return ""
		}
		if _, err := os.Stat(filepath.Join(cwd, token)); err != nil {
			return ""
		}
		return token
	}
	if idx := strings.IndexAny(token, "*?["); idx >= 0 {
		token = token[:idx]
		if token == "" {
			return ""
		}
		if !strings.HasSuffix(token, "/") {
			token = filepath.Dir(token)
		}
	}
	return token
}

func checkShellPathPolicy(p parsedPolicy, workspace string, args toolInput) (bool, string) {
	if !p.hasPathPolicy() {
		return true, ""
	}
	if hasShellVariable(args.Command) || hasShellExpansion(args.Command) {
		return false, "路径策略下禁止 shell 变量展开/命令替换"
	}
	cwdRaw := strings.TrimSpace(args.Cwd)
	if cwdRaw == "" {
		cwdRaw = "."
	}
	cwd := resolvePolicyPath(cwdRaw, workspace, workspace)
	if ok, reason := checkResolvedPathPolicy(p, workspace, cwd, false); !ok {
		return false, reason
	}
	if strings.TrimSpace(args.Command) == "" {
		return true, ""
	}
	for _, token := range shellTokens(args.Command) {
		ref := shellTokenPathRef(token, cwd)
		if ref == "" {
			continue
		}
		candidate := resolvePolicyPath(ref, cwd, workspace)
		if ok, reason := checkResolvedPathPolicy(p, workspace, candidate, false); !ok {
			return false, reason
		}
	}
	return true, ""
}

func checkDomainPolicy(p parsedPolicy, rawURL string) (bool, string) {
	if !p.hasDomainPolicy() {
		return true, ""
	}
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return false, "域名策略拒绝空 URL"
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Hostname() == "" {
		return false, fmt.Sprintf("域名策略无法解析 URL: %s", rawURL)
	}
	host := strings.ToLower(parsed.Hostname())
	for _, pattern := range p.deniedDomains {
		if WildcardMatch(strings.ToLower(strings.TrimSpace(pattern)), host) {
			return false, fmt.Sprintf("域名策略禁止访问 %s（deniedDomains 匹配: %s）", host, pattern)
		}
	}
	if len(p.allowedDomains) > 0 {
		matched := false
		for _, pattern := range p.allowedDomains {
			if WildcardMatch(strings.ToLower(strings.TrimSpace(pattern)), host) {
				matched = true
				break
			}
		}
		if !matched {
			return false, fmt.Sprintf("域名策略不允许访问 %s（当前 allowedDomains: %s）", host, strings.Join(p.allowedDomains, ", "))
		}
	}
	return true, ""
}

func checkCallPolicy(p parsedPolicy, tool string, args toolInput, workspace string) (bool, string) {
	// The bridge's own meta tools must stay reachable: ask_user asks
	// questions, and request_bypass is the admin approval channel for the
	// very restrictions a tool policy imposes. The loopback MCP server is
	// always registered as "feishu" (fxsession), so fx names its tools
	// mcp_feishu_ask_user / mcp_feishu_request_bypass. Exact names only: a
	// substring or suffix match would let any MCP tool whose name merely
	// contains or ends with these words escape the whole policy.
	switch tool {
	case "ask_user", "ask_user_question", "request_bypass",
		"mcp_feishu_ask_user", "mcp_feishu_request_bypass",
		"set_reply_mode", "mcp_feishu_set_reply_mode":
		return true, ""
	}
	if ok, reason := checkToolPolicy(p, tool); !ok {
		return false, reason
	}
	if ok, reason := checkToolPaths(p, tool, args, workspace); !ok {
		return false, reason
	}
	if tool == "web_fetch" {
		if ok, reason := checkDomainPolicy(p, args.URL); !ok {
			return false, reason
		}
	}
	return true, ""
}
