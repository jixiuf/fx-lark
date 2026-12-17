// Package caps turns the --mcp / --skills filters into per-session ACP
// parameters: profile MCP servers passed explicitly, and a mirrored HOME whose
// skill directories hold only the allowed skills.
package caps

import (
	"sort"
	"strings"
)

// Filter is a case-insensitive allowlist/denylist parsed from a flag value.
// Empty or "all" allows everything; "none" allows nothing; otherwise the value
// is a comma-separated list, with "-name" entries removing names when "all" is
// also present.
type Filter struct {
	all   bool
	allow map[string]struct{}
	deny  map[string]struct{}
}

func Parse(spec string) Filter {
	spec = strings.TrimSpace(spec)
	if spec == "" || strings.EqualFold(spec, "all") {
		return Filter{all: true}
	}
	if strings.EqualFold(spec, "none") {
		return Filter{}
	}
	f := Filter{
		allow: make(map[string]struct{}),
		deny:  make(map[string]struct{}),
	}
	hasAll := false
	for _, token := range strings.FieldsFunc(spec, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n'
	}) {
		token = strings.TrimSpace(token)
		if token == "" {
			continue
		}
		switch {
		case strings.EqualFold(token, "all"):
			hasAll = true
		case strings.EqualFold(token, "none"):
			// "none" mixed with names just means start empty.
		case strings.HasPrefix(token, "-"):
			name := strings.ToLower(strings.TrimSpace(token[1:]))
			if name != "" {
				f.deny[name] = struct{}{}
			}
		default:
			f.allow[strings.ToLower(token)] = struct{}{}
		}
	}
	if hasAll && len(f.allow) == 0 {
		f.all = true
	}
	if len(f.allow) == 0 && len(f.deny) > 0 {
		f.all = true
	}
	return f
}

// IsAll reports whether every name passes and no deny rule exists.
func (f Filter) IsAll() bool {
	return f.all && len(f.deny) == 0
}

// IsNone reports whether no name can pass.
func (f Filter) IsNone() bool {
	return !f.all && len(f.allow) == 0
}

func (f Filter) Allows(name string) bool {
	return f.AllowsAny(name)
}

// AllowsAny matches a name against candidate aliases (for skills, both the
// frontmatter name and the directory name). Any denied alias excludes the
// item; otherwise any allowed alias includes it.
func (f Filter) AllowsAny(names ...string) bool {
	lowered := make([]string, 0, len(names))
	for _, name := range names {
		n := strings.ToLower(strings.TrimSpace(name))
		if n == "" {
			continue
		}
		if _, denied := f.deny[n]; denied {
			return false
		}
		lowered = append(lowered, n)
	}
	if f.all {
		return true
	}
	for _, n := range lowered {
		if _, ok := f.allow[n]; ok {
			return true
		}
	}
	return false
}

func (f Filter) String() string {
	if f.IsAll() {
		return "all"
	}
	if f.IsNone() {
		return "none"
	}
	parts := make([]string, 0, len(f.allow)+len(f.deny))
	for name := range f.allow {
		parts = append(parts, name)
	}
	if f.all {
		parts = append(parts, "all")
	}
	for name := range f.deny {
		parts = append(parts, "-"+name)
	}
	sort.Strings(parts)
	return strings.Join(parts, ",")
}
