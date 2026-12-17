// Package skillhook implements the fx PreToolUse hook that enforces a Feishu
// session's skills allow/deny filter by intercepting `skill` tool calls.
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
	} else {
		leaf = filepath.Base(strings.TrimRight(location, "/"))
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

// Decide returns whether the skill tool call described by hookInputJSON is
// allowed by filterSpec, plus a denial reason when it is not.
func Decide(filterSpec string, hookInputJSON []byte) (bool, string, error) {
	filter := caps.Parse(filterSpec)
	if filter.IsAll() {
		return true, "", nil
	}
	var in hookInput
	if err := json.Unmarshal(hookInputJSON, &in); err != nil {
		return false, "无法解析 skill hook 输入", err
	}
	tool := strings.ToLower(strings.TrimSpace(in.ToolName))
	if tool != "skill" && tool != "toolbox" {
		return true, "", nil
	}
	var args toolInput
	if len(in.ToolInput) > 0 {
		if err := json.Unmarshal(in.ToolInput, &args); err != nil {
			return false, "无法解析 skill 参数", err
		}
	}
	var candidates []string
	switch tool {
	case "skill":
		if name := strings.TrimSpace(args.Name); name != "" {
			candidates = append(candidates, name)
		}
		if leaf := locationLeaf(args.Location); leaf != "" {
			candidates = append(candidates, leaf)
		}
		if len(candidates) == 0 {
			return false, fmt.Sprintf("无法识别 skill 名称或位置（当前 skills 过滤: %s）", filter.String()), nil
		}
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
			workspace := strings.TrimSpace(in.ProjectDir)
			if workspace == "" {
				workspace = strings.TrimSpace(in.Cwd)
			}
			for _, skill := range caps.DiscoverSkills(config.HomeDir(), workspace) {
				if strings.EqualFold(skill.Name, target) || strings.EqualFold(skill.DirName, target) {
					isSkill = true
					break
				}
			}
		}
		if !isSkill {
			return true, "", nil
		}
		if leaf := locationLeaf(target); leaf != "" {
			candidates = append(candidates, leaf)
		}
		if len(candidates) == 0 {
			candidates = append(candidates, target)
		}
	}
	if filter.AllowsAny(candidates...) {
		return true, "", nil
	}
	return false, fmt.Sprintf("skills 过滤禁止使用技能 %s（当前过滤: %s）", strings.Join(candidates, "/"), filter.String()), nil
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
