// Package skillhook implements the fx PreToolUse hook that enforces the
// skills filter configured for a Feishu chat.
package skillhook

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"fx-lark/internal/caps"
	"fx-lark/internal/config"
)

// EnvFilter is set on each `fx acp` process to the conversation's effective
// skills filter (all / none / a,b / all,-a).
const EnvFilter = "FX_LARK_SKILLS_FILTER"

// Command policy environment variables hold JSON string arrays of shell
// command patterns for the current chat. Empty/absent means no restriction.
const (
	EnvAllowedCommands = "FX_LARK_ALLOWED_COMMANDS"
	EnvDeniedCommands  = "FX_LARK_DENIED_COMMANDS"
	EnvAllowedTools    = "FX_LARK_ALLOWED_TOOLS"
	EnvDeniedTools     = "FX_LARK_DENIED_TOOLS"
	EnvAllowedPaths    = "FX_LARK_ALLOWED_PATHS"
	EnvDeniedPaths     = "FX_LARK_DENIED_PATHS"
	EnvWritePaths      = "FX_LARK_WRITE_PATHS"
	EnvAllowedDomains  = "FX_LARK_ALLOWED_DOMAINS"
	EnvDeniedDomains   = "FX_LARK_DENIED_DOMAINS"
)

type hookInput struct {
	HookEventName string          `json:"hook_event_name"`
	ToolName      string          `json:"tool_name"`
	ToolInput     json.RawMessage `json:"tool_input"`
	Cwd           string          `json:"cwd"`
	ProjectDir    string          `json:"project_dir"`
}

type toolInput struct {
	Name      string          `json:"name"`
	Location  string          `json:"location"`
	Resource  string          `json:"resource"`
	Open      string          `json:"open"`
	Kind      string          `json:"kind"`
	Run       string          `json:"run"`
	Arguments json.RawMessage `json:"arguments"`
	Path      string          `json:"path"`
	Paths     []string        `json:"paths"`
	Pattern   string          `json:"pattern"`
	Include   string          `json:"include"`
	Command   string          `json:"command"`
	Cwd       string          `json:"cwd"`
	URL       string          `json:"url"`
}

// Decide returns whether a PreToolUse call is allowed by the skills filter on
// the hook input JSON. It returns the denial reason when the call is blocked.
func Decide(filterSpec string, inputJSON []byte) (bool, string, error) {
	return DecideWithPolicy(filterSpec, PolicyEnv{}, inputJSON)
}

// DecideWithCommandPolicy applies both the skills filter and the optional
// per-chat shell command policy (JSON string arrays of wildcard patterns).
func DecideWithCommandPolicy(filterSpec, allowedJSON, deniedJSON string, inputJSON []byte) (bool, string, error) {
	return DecideWithPolicy(filterSpec, PolicyEnv{
		AllowedCommands: allowedJSON,
		DeniedCommands:  deniedJSON,
	}, inputJSON)
}

// DecideWithPolicy applies the skills filter and the per-chat tool, path,
// domain and shell command policies to one PreToolUse hook input.
func DecideWithPolicy(filterSpec string, env PolicyEnv, inputJSON []byte) (bool, string, error) {
	filter := caps.Parse(filterSpec)
	policy, policyErr := parsePolicy(env)
	if policyErr != nil {
		return false, "策略配置无效", policyErr
	}
	if filter.IsAll() && !policy.active() {
		return true, "", nil
	}
	var in hookInput
	if err := json.Unmarshal(inputJSON, &in); err != nil {
		return false, "无法解析 skill hook 输入", err
	}
	tool := strings.ToLower(strings.TrimSpace(in.ToolName))
	workspace := strings.TrimSpace(in.ProjectDir)
	if workspace == "" {
		workspace = strings.TrimSpace(in.Cwd)
	}
	var args toolInput
	if len(in.ToolInput) > 0 {
		if err := json.Unmarshal(in.ToolInput, &args); err != nil {
			return false, "无法解析工具参数", err
		}
	}
	home := config.HomeDir()

	if ok, reason := checkCallPolicy(policy, tool, args, workspace); !ok {
		return false, reason, nil
	}
	if tool == "toolbox" {
		if err := checkToolboxRun(filter, policy, args, home, workspace); err != nil {
			return false, err.Error(), nil
		}
	}
	if tool == "shell" {
		if ok, reason := checkShellCommand(args.Command, policy.allowedCommands, policy.deniedCommands); !ok {
			return false, reason, nil
		}
	}
	if filter.IsAll() {
		return true, "", nil
	}

	deniedSkillList := deniedSkills(filter, home, workspace)

	switch tool {
	case "skill":
		candidates := skillCandidates(args.Name, args.Location)
		if len(candidates) == 0 {
			// fx projects a skill open (toolbox {"open": "..."} or the named
			// form) to tool_name="skill" while keeping the caller's original
			// arguments, so the target may arrive under "open" instead of
			// "name"/"location".
			candidates = skillCandidates(args.Open, args.Open)
		}
		if len(candidates) == 0 {
			return false, fmt.Sprintf("无法识别 skill 名称或位置（当前 skills 过滤: %s）", filter.String()), nil
		}
		if filter.AllowsAny(candidates...) {
			return true, "", nil
		}
		return false, denyReason(filter, candidates...), nil
	case "toolbox":
		if args.Open == "" {
			// toolbox search / run do not load skill instructions.
			return true, "", nil
		}
		if !skillTargetIsSkill(args.Kind, args.Open, home, workspace) {
			return true, "", nil
		}
		target := strings.TrimSpace(args.Open)
		candidates := skillCandidates("", target)
		if len(candidates) == 0 {
			candidates = append(candidates, target)
		}
		if filter.AllowsAny(candidates...) {
			return true, "", nil
		}
		return false, denyReason(filter, candidates...), nil
	case "read_file", "write_file", "edit_file":
		if deniedPathFor(args.Path, workspace, deniedSkillList) {
			return false, denyPathReason(filter, args.Path, deniedSkillList), nil
		}
	case "grep_files", "glob_files":
		if deniedPathFor(args.Path, workspace, deniedSkillList) {
			return false, denyPathReason(filter, args.Path, deniedSkillList), nil
		}
		if referencesDeniedSkill(args.Pattern, deniedSkillList) {
			return false, denyReason(filter, deniedNamesFor(args.Pattern, deniedSkillList)...), nil
		}
	case "shell":
		if args.Cwd != "" && deniedPathFor(args.Cwd, workspace, deniedSkillList) {
			return false, denyPathReason(filter, args.Cwd, deniedSkillList), nil
		}
		if denied := matchDeniedInCommand(args.Command, deniedSkillList); denied != nil {
			return false, denyReason(filter, denied.Name, denied.DirName), nil
		}
	}
	return true, "", nil
}

// maxToolboxRunDepth bounds the nested `toolbox run toolbox ...` chains the
// hook inspects; deeper chains are denied instead of skipped.
const maxToolboxRunDepth = 5

// skillTargetIsSkill reports whether a toolbox `open` target loads a skill's
// instructions: an explicit kind/location, or a name matching a discovered
// skill.
func skillTargetIsSkill(kind, target, home, workspace string) bool {
	kind = strings.ToLower(strings.TrimSpace(kind))
	if kind == "tool" || kind == "mcp_server" {
		return false
	}
	target = strings.TrimSpace(target)
	if target == "" {
		return false
	}
	if kind == "skill" || strings.HasPrefix(target, "skill:") || filepath.IsAbs(target) {
		return true
	}
	for _, skill := range caps.DiscoverSkills(home, workspace) {
		if strings.EqualFold(skill.Name, target) || strings.EqualFold(skill.DirName, target) {
			return true
		}
	}
	return false
}

// checkToolboxRun inspects `toolbox run` chains: the called tool passes the
// same tool/path/domain/command/skill policies, and a nested toolbox run is
// followed recursively up to maxToolboxRunDepth.
func checkToolboxRun(filter caps.Filter, policy parsedPolicy, args toolInput, home, workspace string) error {
	current := args
	for depth := 0; ; depth++ {
		run := strings.ToLower(strings.TrimSpace(current.Run))
		if run == "" {
			return nil
		}
		if depth >= maxToolboxRunDepth {
			return fmt.Errorf("toolbox run 嵌套超过 %d 层，策略拒绝", maxToolboxRunDepth)
		}
		var nested toolInput
		if len(current.Arguments) > 0 && strings.TrimSpace(string(current.Arguments)) != "null" {
			if err := json.Unmarshal(current.Arguments, &nested); err != nil {
				return fmt.Errorf("无法解析 toolbox 参数: %w", err)
			}
		}
		if ok, reason := checkCallPolicy(policy, run, nested, workspace); !ok {
			return errors.New(reason)
		}
		if run == "shell" {
			if ok, reason := checkShellCommand(nested.Command, policy.allowedCommands, policy.deniedCommands); !ok {
				return errors.New(reason)
			}
		}
		if run == "skill" {
			candidates := skillCandidates(nested.Name, nested.Location)
			if len(candidates) > 0 && !filter.AllowsAny(candidates...) {
				return errors.New(denyReason(filter, candidates...))
			}
		}
		if run != "toolbox" {
			return nil
		}
		// A nested toolbox run may itself open a skill; the top-level skills
		// check only sees the outer arguments.
		if nested.Open != "" && skillTargetIsSkill(nested.Kind, nested.Open, home, workspace) {
			candidates := skillCandidates("", nested.Open)
			if len(candidates) == 0 {
				candidates = append(candidates, strings.TrimSpace(nested.Open))
			}
			if !filter.AllowsAny(candidates...) {
				return errors.New(denyReason(filter, candidates...))
			}
		}
		current = nested
	}
}

func checkShellCommand(command string, allowed, denied []string) (bool, string) {
	command = strings.TrimSpace(command)
	if command == "" || (len(allowed) == 0 && len(denied) == 0) {
		return true, ""
	}
	if hasShellExpansion(command) {
		return false, "命令策略禁止 shell 命令替换/展开（$()、反引号、进程替换）"
	}
	segments := splitShellSegments(command)
	for _, pattern := range denied {
		if WildcardMatch(pattern, command) {
			return false, fmt.Sprintf("shell 命令被禁止（匹配: %s）", pattern)
		}
		for _, segment := range segments {
			if WildcardMatch(pattern, segment) {
				return false, fmt.Sprintf("shell 命令被禁止（匹配: %s）", pattern)
			}
		}
	}
	if len(allowed) > 0 {
		if len(segments) == 0 {
			return false, "shell 命令不在允许列表"
		}
		for _, segment := range segments {
			matched := false
			for _, pattern := range allowed {
				if WildcardMatch(pattern, segment) {
					matched = true
					break
				}
			}
			if !matched {
				return false, fmt.Sprintf("shell 命令不在允许列表（不支持: %s）", segment)
			}
		}
	}
	return true, ""
}

// hasShellExpansion reports command substitution or process substitution. The
// hook is a policy gate, not a shell parser, so policy mode rejects these
// rather than trying to evaluate them.
func hasShellExpansion(command string) bool {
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
		if c == '`' {
			return true
		}
		if c == '$' && i+1 < len(command) && command[i+1] == '(' {
			return true
		}
		if (c == '<' || c == '>') && i+1 < len(command) && command[i+1] == '(' {
			return true
		}
	}
	return false
}

// splitShellSegments splits a command on unquoted shell command separators so
// allow/deny patterns are checked against each part, not only the whole line.
func splitShellSegments(command string) []string {
	var out []string
	var cur strings.Builder
	inSingle, inDouble := false, false
	flush := func() {
		segment := strings.TrimSpace(cur.String())
		if segment != "" {
			out = append(out, segment)
		}
		cur.Reset()
	}
	for i := 0; i < len(command); i++ {
		c := command[i]
		if c == '\\' && !inSingle && i+1 < len(command) {
			cur.WriteByte(c)
			i++
			cur.WriteByte(command[i])
			continue
		}
		if c == '\'' && !inDouble {
			inSingle = !inSingle
			cur.WriteByte(c)
			continue
		}
		if c == '"' && !inSingle {
			inDouble = !inDouble
			cur.WriteByte(c)
			continue
		}
		if !inSingle && !inDouble && (c == ';' || c == '\n' || c == '\r' || c == '|' || c == '&') {
			// Keep redirections such as 2>&1 and &>file inside one segment.
			if c == '&' {
				prev := byte(0)
				if i > 0 {
					prev = command[i-1]
				}
				next := byte(0)
				if i+1 < len(command) {
					next = command[i+1]
				}
				if prev == '>' || prev == '<' || next == '>' {
					cur.WriteByte(c)
					continue
				}
			}
			flush()
			if (c == '|' || c == '&') && i+1 < len(command) && command[i+1] == c {
				i++
			}
			continue
		}
		cur.WriteByte(c)
	}
	flush()
	return out
}

// WildcardMatch matches a whole string with * (any sequence) and ? (one rune).
// Exported so other packages (e.g. the bridge's ignoreMessagePatterns) reuse
// the exact same pattern semantics as the hook policies.
func WildcardMatch(pattern, text string) bool {
	p := []rune(pattern)
	t := []rune(text)
	pi, ti := 0, 0
	star, mark := -1, 0
	for ti < len(t) {
		switch {
		case pi < len(p) && (p[pi] == '?' || p[pi] == t[ti]):
			pi++
			ti++
		case pi < len(p) && p[pi] == '*':
			star = pi
			mark = ti
			pi++
		case star >= 0:
			pi = star + 1
			mark++
			ti = mark
		default:
			return false
		}
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}

func skillCandidates(name, location string) []string {
	var candidates []string
	if name = strings.TrimSpace(name); name != "" {
		candidates = append(candidates, name)
	}
	if leaf := locationLeaf(location); leaf != "" {
		candidates = append(candidates, leaf)
	}
	return candidates
}

func denyReason(filter caps.Filter, names ...string) string {
	clean := cleanNames(names)
	if len(clean) == 0 {
		return fmt.Sprintf("skills 过滤禁止使用该技能（当前过滤: %s）", filter.String())
	}
	return fmt.Sprintf("skills 过滤禁止使用技能 %s（当前过滤: %s）", strings.Join(clean, "/"), filter.String())
}

func denyPathReason(filter caps.Filter, path string, denied []caps.SkillInfo) string {
	skill := deniedSkillForPath(path, denied)
	if skill != nil {
		return denyReason(filter, skill.Name, skill.DirName)
	}
	return fmt.Sprintf("skills 过滤禁止访问该路径（当前过滤: %s）", filter.String())
}

func cleanNames(names []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" || seen[strings.ToLower(name)] {
			continue
		}
		seen[strings.ToLower(name)] = true
		out = append(out, name)
	}
	return out
}

func locationLeaf(location string) string {
	location = strings.TrimSpace(location)
	if location == "" {
		return ""
	}
	leaf := location
	if strings.HasPrefix(location, "skill:") {
		if idx := strings.LastIndex(location, "/"); idx >= 0 {
			leaf = location[idx+1:]
		}
		leaf = strings.TrimPrefix(leaf, "skill:")
	} else {
		leaf = filepath.Base(strings.TrimRight(location, `/\`))
	}
	if decoded, err := url.PathUnescape(leaf); err == nil {
		leaf = decoded
	}
	leaf = strings.TrimSpace(leaf)
	if leaf == "." || leaf == string(filepath.Separator) {
		return ""
	}
	return leaf
}

func deniedSkills(filter caps.Filter, home, workspace string) []caps.SkillInfo {
	if filter.IsAll() {
		return nil
	}
	var out []caps.SkillInfo
	for _, skill := range caps.DiscoverSkills(home, workspace) {
		if !filter.AllowsAny(skill.Name, skill.DirName) {
			out = append(out, skill)
		}
	}
	return out
}

func expandPath(raw, base string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if raw == "~" {
		raw = config.HomeDir()
	} else if strings.HasPrefix(raw, "~/") {
		raw = filepath.Join(config.HomeDir(), raw[2:])
	}
	if !filepath.IsAbs(raw) && base != "" {
		raw = filepath.Join(base, raw)
	}
	raw = filepath.Clean(raw)
	if resolved, err := filepath.EvalSymlinks(raw); err == nil {
		raw = filepath.Clean(resolved)
	}
	return raw
}

func withinDir(path, dir string) bool {
	path = filepath.Clean(path)
	dir = filepath.Clean(dir)
	if path == dir {
		return true
	}
	return strings.HasPrefix(path, dir+string(filepath.Separator))
}

func deniedSkillForPath(rawPath string, denied []caps.SkillInfo) *caps.SkillInfo {
	if strings.TrimSpace(rawPath) == "" {
		return nil
	}
	home := config.HomeDir()
	// Try the absolute/relative form and both existing/raw paths so symlinks
	// and relative paths under the workspace are caught.
	forms := []string{expandPath(rawPath, "")}
	if !filepath.IsAbs(strings.TrimSpace(rawPath)) {
		forms = append(forms, filepath.Clean(rawPath))
	}
	forms = append(forms, expandPath(rawPath, home))
	for _, form := range forms {
		if form == "" {
			continue
		}
		for i := range denied {
			skill := &denied[i]
			if withinDir(form, expandPath(skill.Path, "")) || withinDir(form, filepath.Clean(skill.Path)) {
				return skill
			}
		}
	}
	return nil
}

func deniedPathFor(rawPath, workspace string, denied []caps.SkillInfo) bool {
	if strings.TrimSpace(rawPath) == "" {
		return false
	}
	if skill := deniedSkillForPath(rawPath, denied); skill != nil {
		return true
	}
	if !filepath.IsAbs(strings.TrimSpace(rawPath)) && workspace != "" {
		return deniedSkillForPath(expandPath(rawPath, workspace), denied) != nil
	}
	return false
}

func referencesDeniedSkill(text string, denied []caps.SkillInfo) bool {
	if text == "" {
		return false
	}
	lower := strings.ToLower(text)
	for i := range denied {
		skill := &denied[i]
		for _, token := range skillPathTokens(skill) {
			if token != "" && strings.Contains(lower, strings.ToLower(token)) {
				return true
			}
		}
		if skillNameMentioned(lower, skill) {
			return true
		}
	}
	return false
}

func deniedNamesFor(text string, denied []caps.SkillInfo) []string {
	lower := strings.ToLower(text)
	var out []string
	for i := range denied {
		skill := &denied[i]
		if skillNameMentioned(lower, skill) || containsAny(lower, skillPathTokens(skill)) {
			out = append(out, skill.Name, skill.DirName)
		}
	}
	return cleanNames(out)
}

func skillNameMentioned(lower string, skill *caps.SkillInfo) bool {
	hasSkillContext := strings.Contains(lower, "skill") ||
		strings.Contains(lower, ".agents") ||
		strings.Contains(lower, ".claude") ||
		strings.Contains(lower, ".codex") ||
		strings.Contains(lower, ".claw") ||
		strings.Contains(lower, "opencode")
	for _, name := range []string{skill.Name, skill.DirName} {
		name = strings.ToLower(strings.TrimSpace(name))
		if name == "" {
			continue
		}
		// A bare skill name is too broad for shell commands; require skill
		// context such as "skills/<name>", "<name>/SKILL.md", or "skill <name>".
		if strings.Contains(lower, "skills/"+name) ||
			strings.Contains(lower, name+"/skill.md") ||
			strings.Contains(lower, name+"/skill") ||
			strings.Contains(lower, "skill "+name) ||
			strings.Contains(lower, "skill:"+name) ||
			(hasSkillContext && strings.Contains(lower, name)) {
			return true
		}
	}
	return false
}

func skillPathTokens(skill *caps.SkillInfo) []string {
	path := filepath.Clean(skill.Path)
	tokens := []string{path}
	if home := filepath.Clean(config.HomeDir()); strings.HasPrefix(path, home+string(filepath.Separator)) {
		tokens = append(tokens, strings.TrimPrefix(path, home+string(filepath.Separator)))
	}
	for _, root := range append(caps.GlobalSkillRoots(config.HomeDir()), caps.WorkspaceSkillRoots("")...) {
		root = filepath.Clean(root)
		if strings.HasPrefix(path, root+string(filepath.Separator)) {
			tokens = append(tokens, filepath.Join(filepath.Base(root), skill.DirName))
			tokens = append(tokens, filepath.Join("skills", skill.DirName))
		}
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil && resolved != path {
		tokens = append(tokens, filepath.Clean(resolved))
	}
	return tokens
}

func containsAny(text string, tokens []string) bool {
	for _, token := range tokens {
		if token != "" && strings.Contains(text, strings.ToLower(token)) {
			return true
		}
	}
	return false
}

func matchDeniedInCommand(command string, denied []caps.SkillInfo) *caps.SkillInfo {
	if strings.TrimSpace(command) == "" {
		return nil
	}
	lower := strings.ToLower(command)
	for i := range denied {
		skill := &denied[i]
		if containsAny(lower, skillPathTokens(skill)) || skillNameMentioned(lower, skill) {
			return skill
		}
	}
	// Wildcard/root reads such as `cat ~/.agents/skills/*/SKILL.md` don't name
	// one skill, but still expose every denied skill under a skill root.
	if strings.Contains(lower, "skill.md") && len(denied) > 0 {
		if strings.Contains(lower, "*") || containsAny(lower, []string{
			"skills/", "/skills", ".agents", ".claude", ".codex", ".claw", "opencode",
		}) {
			return &denied[0]
		}
	}
	return nil
}

// Run executes the hook from stdin/stdout. On denial it writes a standard
// PreToolUse JSON answer so fx reports the reason and rejects the call.
func Run(r io.Reader, w io.Writer, getenv func(string) string) int {
	filterSpec := getenv(EnvFilter)
	input, err := io.ReadAll(io.LimitReader(r, 2<<20))
	if err != nil {
		writeDeny(w, "读取 skill hook 输入失败")
		return 0
	}
	env := PolicyEnv{
		AllowedCommands: getenv(EnvAllowedCommands),
		DeniedCommands:  getenv(EnvDeniedCommands),
		AllowedTools:    getenv(EnvAllowedTools),
		DeniedTools:     getenv(EnvDeniedTools),
		AllowedPaths:    getenv(EnvAllowedPaths),
		DeniedPaths:     getenv(EnvDeniedPaths),
		WritePaths:      getenv(EnvWritePaths),
		AllowedDomains:  getenv(EnvAllowedDomains),
		DeniedDomains:   getenv(EnvDeniedDomains),
	}
	allowed, reason, err := DecideWithPolicy(filterSpec, env, input)
	if err != nil {
		writeDeny(w, reason)
		return 0
	}
	if !allowed {
		writeDeny(w, reason)
	}
	return 0
}

func writeDeny(w io.Writer, reason string) {
	_ = json.NewEncoder(w).Encode(map[string]any{
		"hookSpecificOutput": map[string]any{
			"hookEventName":            "PreToolUse",
			"permissionDecision":       "deny",
			"permissionDecisionReason": reason,
		},
	})
}

// Main is the CLI entry point for the hidden subcommand.
func Main() int {
	return Run(os.Stdin, os.Stdout, os.Getenv)
}
