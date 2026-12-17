package caps

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
)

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
