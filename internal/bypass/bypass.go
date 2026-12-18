// Package bypass stores per-chat capability bypass grants approved by admins
// in chat. Group-scoped grants are persisted to a managed TOML file and
// survive restarts; topic-scoped grants live in the bridge's memory only.
package bypass

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/BurntSushi/toml"
)

// Restriction types a grant can unlock.
const (
	TypeAll      = "all"
	TypeSkills   = "skills"
	TypeTools    = "tools"
	TypePaths    = "paths"
	TypeDomains  = "domains"
	TypeCommands = "commands"
)

// ValidType reports whether t names a known restriction type.
func ValidType(t string) bool {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case TypeAll, TypeSkills, TypeTools, TypePaths, TypeDomains, TypeCommands:
		return true
	}
	return false
}

// NormalizeType lowercases and trims a restriction type.
func NormalizeType(t string) string {
	return strings.ToLower(strings.TrimSpace(t))
}

// Grant allows openID ("" = everyone in the chat) to bypass one restriction
// type in a chat. Group grants are persisted; topic grants stay in memory.
type Grant struct {
	ChatID     string `toml:"chat_id"`
	Type       string `toml:"type"`
	OpenID     string `toml:"open_id,omitempty"`
	Reason     string `toml:"reason,omitempty"`
	ApprovedBy string `toml:"approved_by,omitempty"`
	CreatedAt  string `toml:"created_at,omitempty"`
}

// Describe renders a grant for chat messages and tool results.
func (g Grant) Describe() string {
	target := "所有人"
	if g.OpenID != "" {
		target = g.OpenID
	}
	return fmt.Sprintf("%s 在 %s 内绕过 %s 限制", target, g.ChatID, g.Type)
}

// Store holds the persisted group grants. The zero value is usable with an
// empty in-memory set; writes fail until a path is set.
type Store struct {
	mu     sync.Mutex
	path   string
	grants []Grant
	// loadErr records why the persisted file could not be read; writes are
	// refused while it is set so a corrupt file is never appended to.
	loadErr error
}

// Open loads the persisted grants from path. A missing file starts empty.
func Open(path string) (*Store, error) {
	s := &Store{path: path}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return s, nil
		}
		s.loadErr = err
		return s, nil
	}
	var parsed struct {
		Grants []Grant `toml:"grant"`
	}
	if err := toml.Unmarshal(raw, &parsed); err != nil {
		s.loadErr = fmt.Errorf("parse %s: %w", path, err)
		return s, nil
	}
	s.grants = parsed.Grants
	return s, nil
}

// LoadErr reports why the persisted grant file could not be read; writes are
// refused while it is set.
func (s *Store) LoadErr() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadErr
}

// GrantsFor returns a snapshot of the persisted grants for chatID that cover
// openID (a grant with an empty OpenID covers everyone).
func (s *Store) GrantsFor(chatID, openID string) []Grant {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Grant, 0, len(s.grants))
	for _, g := range s.grants {
		if g.ChatID != chatID {
			continue
		}
		if g.OpenID != "" && g.OpenID != openID {
			continue
		}
		out = append(out, g)
	}
	return out
}

// AddGroupGrant appends a grant to the store and persists it.
func (s *Store) AddGroupGrant(g Grant) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return fmt.Errorf("授权文件不可写: %w", s.loadErr)
	}
	if s.path == "" {
		return fmt.Errorf("授权文件路径未配置")
	}
	if !ValidType(g.Type) {
		return fmt.Errorf("未知的限制类型: %s", g.Type)
	}
	if g.CreatedAt == "" {
		g.CreatedAt = time.Now().Format(time.RFC3339)
	}
	if err := s.appendToFile(g); err != nil {
		return err
	}
	s.grants = append(s.grants, g)
	return nil
}

func (s *Store) appendToFile(g Grant) error {
	var b strings.Builder
	if _, err := os.Stat(s.path); err != nil {
		b.WriteString("# fx-lark 群级绕过授权（管理员在聊天中批准后自动追加；可手动编辑或删除条目）\n")
		b.WriteString("# type 可取: all / skills / tools / paths / domains / commands；open_id 为空表示该群所有人\n")
	}
	b.WriteString("\n[[grant]]\n")
	fmt.Fprintf(&b, "chat_id = %s\n", tomlString(g.ChatID))
	fmt.Fprintf(&b, "type = %s\n", tomlString(g.Type))
	if g.OpenID != "" {
		fmt.Fprintf(&b, "open_id = %s\n", tomlString(g.OpenID))
	}
	if g.Reason != "" {
		fmt.Fprintf(&b, "reason = %s\n", tomlString(g.Reason))
	}
	if g.ApprovedBy != "" {
		fmt.Fprintf(&b, "approved_by = %s\n", tomlString(g.ApprovedBy))
	}
	fmt.Fprintf(&b, "created_at = %s\n", tomlString(g.CreatedAt))

	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(s.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(b.String())
	return err
}

func tomlString(s string) string {
	// json.Marshal produces a double-quoted escaped string, which is also a
	// valid TOML basic string for the values stored here.
	raw, err := json.Marshal(s)
	if err != nil {
		return `""`
	}
	return string(raw)
}
