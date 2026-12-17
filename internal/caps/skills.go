package caps

import (
	"bufio"
	"crypto/sha1"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

var topLevelControlled = map[string]bool{
	".fx":     true,
	".config": true,
	".codex":  true,
	".claude": true,
	".agents": true,
	".claw":   true,
}

// ShadowHome is a mirrored HOME whose skill roots contain only the allowed
// skills. fx acp is started with HOME=Dir and FX_SKILL_SYMLINK_AUTHORITIES set
// so symlinked skills resolve into the real roots.
type ShadowHome struct {
	Dir                string
	SymlinkAuthorities []string
	SkillRoots         []string
	IncludedSkills     []string
	OmittedSkills      []string
	ExtraEnv           []string
}

// DefaultShadowHomeDir is where the mirrored HOME is built for the default
// skills filter.
func DefaultShadowHomeDir(realHome string) string {
	return filepath.Join(realHome, ".fx-lark", "home")
}

// ShadowHomeDir returns a deterministic mirrored HOME directory for a
// non-default skills filter, so different per-chat filters do not overwrite
// each other's shadow homes.
func ShadowHomeDir(realHome string, filter Filter) string {
	sum := sha1.Sum([]byte(filter.String()))
	return filepath.Join(realHome, ".fx-lark", "home-"+hex.EncodeToString(sum[:])[:10])
}

// BuildShadowHome creates shadowDir for the given skill filter. When the
// filter allows everything it returns an empty ShadowHome and leaves the real
// HOME in use.
func BuildShadowHome(realHome, shadowDir string, filter Filter) (ShadowHome, error) {
	if filter.IsAll() {
		return ShadowHome{}, nil
	}
	realHome, err := filepath.Abs(realHome)
	if err != nil {
		return ShadowHome{}, err
	}
	if shadowDir == "" {
		return ShadowHome{}, nil
	}
	shadowDir, err = filepath.Abs(shadowDir)
	if err != nil {
		return ShadowHome{}, err
	}

	// Preserve the bot's fx sessions across rebuilds of the mirrored HOME.
	backupDir := shadowDir + ".sessions-backup"
	_ = os.RemoveAll(backupDir)
	sessionsPath := filepath.Join(shadowDir, ".fx", "sessions")
	if _, err := os.Stat(sessionsPath); err == nil {
		if err := os.Rename(sessionsPath, backupDir); err != nil {
			return ShadowHome{}, err
		}
	}
	if err := os.RemoveAll(shadowDir); err != nil {
		return ShadowHome{}, err
	}
	if err := os.MkdirAll(filepath.Join(shadowDir, ".fx"), 0o700); err != nil {
		return ShadowHome{}, err
	}
	defer func() {
		if _, err := os.Stat(backupDir); err == nil {
			_ = os.Rename(backupDir, filepath.Join(shadowDir, ".fx", "sessions"))
		}
	}()

	var authorities []string
	var roots []string
	var included, omitted []string

	populate := func(realRoot, shadowRoot string) error {
		info, err := os.Stat(realRoot)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if !info.IsDir() {
			return nil
		}
		if err := os.MkdirAll(shadowRoot, 0o700); err != nil {
			return err
		}
		entries, err := os.ReadDir(realRoot)
		if err != nil {
			return err
		}
		authorities = append(authorities, realRoot)
		roots = append(roots, realRoot)
		for _, entry := range entries {
			candidate := filepath.Join(realRoot, entry.Name())
			info, err := os.Stat(candidate)
			if err != nil || !info.IsDir() {
				continue
			}
			name := readSkillName(candidate, entry.Name())
			if !filter.AllowsAny(name, entry.Name()) {
				omitted = append(omitted, entry.Name())
				continue
			}
			if err := os.Symlink(candidate, filepath.Join(shadowRoot, entry.Name())); err != nil {
				return err
			}
			included = append(included, entry.Name())
		}
		return nil
	}

	entries, err := os.ReadDir(realHome)
	if err != nil {
		return ShadowHome{}, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == ".fx-lark" || name == ".fx" {
			continue
		}
		realPath := filepath.Join(realHome, name)
		if !topLevelControlled[name] {
			if err := os.Symlink(realPath, filepath.Join(shadowDir, name)); err != nil {
				return ShadowHome{}, err
			}
			continue
		}
		if name == ".config" {
			if err := mirrorDir(realPath, filepath.Join(shadowDir, name), map[string]bool{"opencode": true}); err != nil {
				return ShadowHome{}, err
			}
			realOpencode := filepath.Join(realPath, "opencode")
			if _, err := os.Stat(realOpencode); err == nil {
				if err := mirrorDir(realOpencode, filepath.Join(shadowDir, name, "opencode"), map[string]bool{"skills": true}); err != nil {
					return ShadowHome{}, err
				}
				if err := populate(filepath.Join(realOpencode, "skills"), filepath.Join(shadowDir, name, "opencode", "skills")); err != nil {
					return ShadowHome{}, err
				}
			}
			continue
		}
		// .codex, .claude, .agents, .claw
		if err := mirrorDir(realPath, filepath.Join(shadowDir, name), map[string]bool{"skills": true}); err != nil {
			return ShadowHome{}, err
		}
		if _, err := os.Stat(realPath); err == nil {
			if err := populate(filepath.Join(realPath, "skills"), filepath.Join(shadowDir, name, "skills")); err != nil {
				return ShadowHome{}, err
			}
		}
	}

	if err := buildShadowFxDir(realHome, shadowDir); err != nil {
		return ShadowHome{}, err
	}
	if err := populate(filepath.Join(realHome, ".fx", "skills"), filepath.Join(shadowDir, ".fx", "skills")); err != nil {
		return ShadowHome{}, err
	}

	sort.Strings(authorities)
	sort.Strings(roots)
	sort.Strings(included)
	sort.Strings(omitted)
	extra := []string{"HOME=" + shadowDir}
	if len(authorities) > 0 {
		existing := os.Getenv("FX_SKILL_SYMLINK_AUTHORITIES")
		parts := authorities
		if existing != "" {
			parts = append([]string{existing}, authorities...)
		}
		extra = append(extra, "FX_SKILL_SYMLINK_AUTHORITIES="+strings.Join(uniqueStrings(parts), ":"))
	}
	return ShadowHome{
		Dir:                shadowDir,
		SymlinkAuthorities: authorities,
		SkillRoots:         roots,
		IncludedSkills:     included,
		OmittedSkills:      omitted,
		ExtraEnv:           extra,
	}, nil
}

// buildShadowFxDir builds shadowDir/.fx as a real directory with copied
// configuration files (fx rejects symlinked durable paths), symlinked state
// folders other than sessions/skills, and no skills (populated separately).
func buildShadowFxDir(realHome, shadowDir string) error {
	realFx := filepath.Join(realHome, ".fx")
	shadowFx := filepath.Join(shadowDir, ".fx")
	if err := os.MkdirAll(shadowFx, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(realFx)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == "skills" || name == "sessions" {
			continue
		}
		if strings.HasSuffix(name, ".lock") || name == "history.jsonl" || name == "history.lock" {
			continue
		}
		realPath := filepath.Join(realFx, name)
		info, err := os.Stat(realPath)
		if err != nil {
			continue
		}
		shadowPath := filepath.Join(shadowFx, name)
		if info.IsDir() {
			if err := os.Symlink(realPath, shadowPath); err != nil {
				return err
			}
			continue
		}
		if !info.Mode().IsRegular() || info.Size() > 2<<20 {
			continue
		}
		if err := copyFile(realPath, shadowPath, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// mirrorDir creates shadowDir and symlinks every child of realDir except the
// names in skip.
func mirrorDir(realDir, shadowDir string, skip map[string]bool) error {
	info, err := os.Stat(realDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if !info.IsDir() {
		return nil
	}
	if err := os.MkdirAll(shadowDir, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(realDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if skip[name] {
			continue
		}
		if err := os.Symlink(filepath.Join(realDir, name), filepath.Join(shadowDir, name)); err != nil {
			return err
		}
	}
	return nil
}

func uniqueStrings(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}

// readSkillName returns the skill's frontmatter name, or the directory name
// when the file has no readable name.
func readSkillName(dir, fallback string) string {
	for _, fileName := range []string{"SKILL.md", "skill.md"} {
		file, err := os.Open(filepath.Join(dir, fileName))
		if err != nil {
			continue
		}
		name := parseSkillFrontmatterName(file)
		file.Close()
		if name != "" {
			return name
		}
	}
	return fallback
}

func parseSkillFrontmatterName(file *os.File) string {
	scanner := bufio.NewScanner(file)
	buf := make([]byte, 0, 4096)
	scanner.Buffer(buf, 64*1024)
	lineNo := 0
	inFrontmatter := false
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		lineNo++
		if lineNo == 1 {
			if line == "---" {
				inFrontmatter = true
				continue
			}
			return ""
		}
		if !inFrontmatter {
			return ""
		}
		if line == "---" {
			break
		}
		if strings.HasPrefix(line, "name:") {
			value := strings.TrimSpace(strings.TrimPrefix(line, "name:"))
			value = strings.Trim(value, `"'`)
			if value != "" {
				return value
			}
		}
	}
	return ""
}
