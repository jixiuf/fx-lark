package bridge

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"fx-lark/internal/feishu"
	"fx-lark/internal/fxsession"
)

const maxPromptFileTextBytes = 64 << 10

func sanitizeFileName(name, fallback string) string {
	name = strings.TrimSpace(strings.ReplaceAll(name, "\\", "/"))
	name = filepath.Base(name)
	name = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 || r == '/' || r == '\\' {
			return '_'
		}
		return r
	}, name)
	name = strings.Trim(name, ". ")
	if name == "" || name == "." || name == ".." {
		name = fallback
	}
	runes := []rune(name)
	if len(runes) > 120 {
		name = string(runes[:120])
	}
	return name
}

func isTextContent(data []byte, mimeType string) bool {
	mime := strings.ToLower(strings.TrimSpace(strings.Split(mimeType, ";")[0]))
	switch {
	case strings.HasPrefix(mime, "text/"),
		mime == "application/json",
		mime == "application/xml",
		mime == "application/javascript",
		mime == "application/yaml",
		mime == "application/x-yaml",
		strings.HasSuffix(mime, "+json"),
		strings.HasSuffix(mime, "+xml"):
		return true
	}
	if len(data) == 0 {
		return true
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return false
	}
	return utf8.Valid(data)
}

func truncateUTF8(data []byte, max int) (string, bool) {
	if len(data) <= max {
		return string(data), false
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(data[cut]) {
		cut--
	}
	return string(data[:cut]), true
}

// fetchMessageFiles downloads Feishu file resources into the session workspace
// and returns ACP prompt attachments. Text files include their contents (bounded)
// in the resource text; binary files include a short description and local path.
func (b *Bridge) fetchMessageFiles(ctx context.Context, workspace, messageID string, refs []feishu.FileRef) []fxsession.File {
	if len(refs) == 0 {
		return nil
	}
	if workspace == "" {
		workspace = b.cfg.Workspace
	}
	if workspace == "" {
		workspace = "."
	}
	messageDir := filepath.Join(workspace, ".fx-lark-files", sanitizeFileName(messageID, "message"))
	if err := os.MkdirAll(messageDir, 0o700); err != nil {
		b.debugf("create file dir for %s failed: %v", messageID, err)
		return nil
	}
	var files []fxsession.File
	usedNames := make(map[string]int)
	for i, ref := range refs {
		fetchCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		data, mimeType, err := b.feishu.GetMessageResource(fetchCtx, messageID, ref.FileKey, "file")
		cancel()
		if err != nil {
			b.debugf("fetch file %s from %s failed: %v", ref.FileKey, messageID, err)
			continue
		}
		fallback := fmt.Sprintf("file-%d", i+1)
		name := sanitizeFileName(ref.FileName, fallback)
		usedNames[strings.ToLower(name)]++
		if count := usedNames[strings.ToLower(name)]; count > 1 {
			ext := filepath.Ext(name)
			base := strings.TrimSuffix(name, ext)
			name = fmt.Sprintf("%s-%d%s", base, count, ext)
		}
		absPath, err := filepath.Abs(filepath.Join(messageDir, name))
		if err != nil {
			b.debugf("resolve file path for %s failed: %v", name, err)
			continue
		}
		if err := os.WriteFile(absPath, data, 0o600); err != nil {
			b.debugf("write file %s failed: %v", absPath, err)
			continue
		}
		var text string
		if isTextContent(data, mimeType) {
			content, truncated := truncateUTF8(data, maxPromptFileTextBytes)
			text = content
			if truncated {
				text += "\n…（文件内容过长，已截断；完整文件：" + absPath + "）"
			}
		} else {
			text = fmt.Sprintf("（二进制文件：%s，%d 字节，已保存到本地：%s）", mimeType, len(data), absPath)
		}
		files = append(files, fxsession.File{
			Name:     name,
			Path:     absPath,
			MIMEType: mimeType,
			Text:     text,
		})
		b.debugf("attached file %s from %s mime=%s bytes=%d path=%s", ref.FileKey, messageID, mimeType, len(data), absPath)
	}
	return files
}
