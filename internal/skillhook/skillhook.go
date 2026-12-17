// Package skillhook implements the fx PreToolUse hook that enforces the
// skills filter configured for a Feishu chat.
package skillhook

import (
	"encoding/json"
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

type hookInput struct {
	HookEventName string          `json:"hook_event_name"`
	ToolName      string          `json:"tool_name"`
	ToolInput     json.RawMessage `json:"tool_input"`
	Cwd           string          `json:"cwd"`
	ProjectDir    string          `json:"project_dir"`
}

type toolInput struct {
	Name     string `json:"name"`
	Location string `json:"location"`
	Resource string `json:"resource"`
	Open     string `json:"open"`
	Kind     string `json:"kind"`
	Path     string `json:"path"`
	Pattern  string `json:"pattern"`
	Command  string `json:"command"`
	Cwd      string `json:"cwd"`
}

// Decide returns whether a PreToolUse call is allowed by the skills filter on
// the hook input JSON. It returns the denial reason when the call is blocked.
func Decide(filterSpec string, inputJSON []byte) (bool, string, error) {
	filter := caps.Parse(filterSpec)
	if filter.IsAll() {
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
	home := config.HomeDir()
	denied := deniedSkills(filter, home, workspace)

	var args toolInput
	if len(in.ToolInput) > 0 {
		if err := json.Unmarshal(in.ToolInput, &args); err != nil {
			return false, "无法解析 skill 参数", err
		}
	}
	switch tool {
	case "skill":
		candidates := skillCandidates(args.Name, args.Location)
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
		kind := strings.ToLower(strings.TrimSpace(args.Kind))
		if kind == "tool" || kind == "mcp_server" {
			return true, "", nil
		}
		target := strings.TrimSpace(args.Open)
		isSkill := kind == "skill" || strings.HasPrefix(target, "skill:") || filepath.IsAbs(target)
		if !isSkill {
			for _, skill := range caps.DiscoverSkills(home, workspace) {
				if strings.EqualFold(skill.Name, target) || strings.EqualFold(skill.DirName, target) {
					isSkill = true
					break
				}
			}
		}
		if !isSkill {
			return true, "", nil
		}
		candidates := skillCandidates("", target)
		if len(candidates) == 0 {
			candidates = append(candidates, target)
		}
		if filter.AllowsAny(candidates...) {
			return true, "", nil
		}
		return false, denyReason(filter, candidates...), nil
	case "read_file", "write_file", "edit_file":
		if deniedPathFor(args.Path, workspace, denied) {
			return false, denyPathReason(filter, args.Path, denied), nil
		}
	case "grep_files", "glob_files":
		if deniedPathFor(args.Path, workspace, denied) {
			return false, denyPathReason(filter, args.Path, denied), nil
		}
		if referencesDeniedSkill(args.Pattern, denied) {
			return false, denyReason(filter, deniedNamesFor(args.Pattern, denied)...), nil
		}
	case "shell":
		if args.Cwd != "" && deniedPathFor(args.Cwd, workspace, denied) {
			return false, denyPathReason(filter, args.Cwd, denied), nil
		}
		if denied := matchDeniedInCommand(args.Command, denied); denied != nil {
			return false, denyReason(filter, denied.Name, denied.DirName), nil
		}
	}
	return true, "", nil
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
	if caps.Parse(filterSpec).IsAll() {
		return 0
	}
	input, err := io.ReadAll(io.LimitReader(r, 2<<20))
	if err != nil {
		writeDeny(w, "读取 skill hook 输入失败")
		return 0
	}
	allowed, reason, err := Decide(filterSpec, input)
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
