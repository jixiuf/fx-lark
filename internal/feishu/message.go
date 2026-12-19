package feishu

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// Mention is one @mention in an inbound message.
type Mention struct {
	Key           string
	OpenID        string
	UnionID       string
	UserID        string
	Name          string
	MentionedType string
}

// Message is the normalized inbound Feishu message used by the bridge.
type Message struct {
	MessageID    string
	ChatID       string
	ChatType     string
	ThreadID     string
	RootID       string
	ParentID     string
	SenderOpenID string
	SenderType   string
	MsgType      string
	Content      string
	Mentions     []Mention
}

var mentionPlaceholder = regexp.MustCompile(`@_user_\d+`)

// ConversationKey maps a message to the fx session bucket.
//
// Reply chains and topics are keyed by the topic/reply root message id: a
// topic's root message is the message the topic was created on, and every
// later message inside that topic carries root_id pointing at it. A bare
// top-level group message that mentions the bot — and a bare p2p message that
// actively @-mentions the bot — is a potential topic root (Feishu does not
// attach thread_id/root_id to it until the first reply), so it is keyed by its
// own message_id; replies created by reply_in_thread anchor on that same
// message and continue the same session. A bare p2p message without any
// mention keeps the chat-wide shared session.
func ConversationKey(m *Message) string {
	if m.ChatType == "p2p" {
		if thread := threadRoot(m); thread != "" {
			return fmt.Sprintf("p2p:%s:thread:%s", m.SenderOpenID, thread)
		}
		return "p2p:" + m.SenderOpenID
	}
	if thread := threadRoot(m); thread != "" {
		return fmt.Sprintf("group:%s:thread:%s", m.ChatID, thread)
	}
	return "group:" + m.ChatID
}

// threadRoot returns the topic-root message id the message belongs to, or ""
// when the message is outside any topic: replies carry root_id; a topic root
// message (thread_id set, no root_id) keys by its own message_id so replies
// inside the topic (which carry root_id = this message_id) land in the same
// session instead of a thread_id-keyed one; a bare message with mentions is a
// potential topic root keyed by itself.
func threadRoot(m *Message) string {
	thread := m.RootID
	if thread == "" && m.ThreadID != "" {
		thread = m.MessageID
		if thread == "" {
			thread = m.ThreadID
		}
	}
	if thread == "" {
		thread = m.ParentID
	}
	if thread == "" && len(m.Mentions) > 0 && m.MessageID != "" {
		thread = m.MessageID
	}
	return thread
}

// IsMentioned reports whether this message @mentions the bot. When botOpenID
// is unknown, any mention of a bot (or any mention at all) counts.
func (m *Message) IsMentioned(botOpenID string) bool {
	if len(m.Mentions) == 0 {
		return false
	}
	if botOpenID == "" {
		for _, mention := range m.Mentions {
			if mention.MentionedType == "bot" || mention.MentionedType == "" {
				return true
			}
		}
		return false
	}
	for _, mention := range m.Mentions {
		if mention.OpenID == botOpenID || mention.UnionID == botOpenID || mention.UserID == botOpenID {
			return true
		}
	}
	return false
}

// AddressesOthers reports whether the message @-mentions someone other than
// this bot — a concrete member id (user or bot) that is not ours. A mention
// without a member id (@所有人) does not count.
func (m *Message) AddressesOthers(botOpenID string) bool {
	for _, mention := range m.Mentions {
		id := mention.OpenID
		if id == "" {
			id = mention.UnionID
		}
		if id == "" {
			id = mention.UserID
		}
		if id == "" {
			continue
		}
		if botOpenID != "" && id == botOpenID {
			continue
		}
		return true
	}
	return false
}

// ParseContent extracts plain user text from a text or post message. It
// returns an error for message kinds this bridge does not handle yet.
func ParseContent(m *Message, botOpenID string) (string, error) {
	switch m.MsgType {
	case "text":
		var body struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal([]byte(m.Content), &body); err != nil {
			text := m.Content
			return cleanMentionText(text, botOpenID), nil
		}
		return cleanMentionText(body.Text, botOpenID), nil
	case "post":
		return parsePost(m.Content, botOpenID)
	case "image":
		// Image content is attached to the prompt as an image block.
		return "", nil
	case "file":
		// File content is downloaded and attached to the prompt.
		return "", nil
	case "merge_forward":
		// Content is expanded from the message-detail API at prompt time.
		return "", nil
	case "interactive":
		return "[interactive]\n" + truncate(m.Content, 1500), nil
	default:
		return "", fmt.Errorf("暂不支持 %s 消息，请发送文本、图片或文件", m.MsgType)
	}
}

// ExtractImageKeys returns image_key values from an image message or a post
// message containing images.
func ExtractImageKeys(m *Message) []string {
	if m == nil {
		return nil
	}
	switch m.MsgType {
	case "image":
		var body struct {
			ImageKey string `json:"image_key"`
		}
		if json.Unmarshal([]byte(m.Content), &body) == nil && body.ImageKey != "" {
			return []string{body.ImageKey}
		}
	case "post":
		var raw any
		if json.Unmarshal([]byte(m.Content), &raw) == nil {
			var keys []string
			collectImageKeys(raw, &keys)
			return uniqueKeys(keys)
		}
	}
	return nil
}

// FileRef identifies a file resource attached to a Feishu message.
type FileRef struct {
	FileKey  string
	FileName string
}

// ExtractFileRefs returns file_key/file_name pairs from a file message or a
// post message containing file nodes.
func ExtractFileRefs(m *Message) []FileRef {
	if m == nil {
		return nil
	}
	switch m.MsgType {
	case "file":
		return parseFileRef(m.Content)
	case "post":
		var raw any
		if json.Unmarshal([]byte(m.Content), &raw) == nil {
			var refs []FileRef
			collectFileRefs(raw, &refs)
			return uniqueFileRefs(refs)
		}
	}
	return nil
}

func parseFileRef(raw string) []FileRef {
	var body struct {
		FileKey  string `json:"file_key"`
		FileName string `json:"file_name"`
	}
	if json.Unmarshal([]byte(raw), &body) != nil || body.FileKey == "" {
		return nil
	}
	return []FileRef{{FileKey: body.FileKey, FileName: body.FileName}}
}

func collectFileRefs(v any, out *[]FileRef) {
	switch value := v.(type) {
	case map[string]any:
		if key, ok := value["file_key"].(string); ok && key != "" {
			name, _ := value["file_name"].(string)
			*out = append(*out, FileRef{FileKey: key, FileName: name})
		}
		for _, child := range value {
			collectFileRefs(child, out)
		}
	case []any:
		for _, child := range value {
			collectFileRefs(child, out)
		}
	}
}

func uniqueFileRefs(refs []FileRef) []FileRef {
	seen := make(map[string]bool, len(refs))
	out := make([]FileRef, 0, len(refs))
	for _, ref := range refs {
		if seen[ref.FileKey] {
			continue
		}
		seen[ref.FileKey] = true
		out = append(out, ref)
	}
	return out
}

func collectImageKeys(v any, out *[]string) {
	switch value := v.(type) {
	case map[string]any:
		if key, ok := value["image_key"].(string); ok && key != "" {
			*out = append(*out, key)
		}
		for _, child := range value {
			collectImageKeys(child, out)
		}
	case []any:
		for _, child := range value {
			collectImageKeys(child, out)
		}
	}
}

func uniqueKeys(keys []string) []string {
	seen := make(map[string]bool, len(keys))
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, key)
	}
	return out
}

func cleanMentionText(text, botOpenID string) string {
	text = mentionPlaceholder.ReplaceAllString(text, "")
	if botOpenID != "" {
		text = strings.ReplaceAll(text, "@"+botOpenID, "")
		text = strings.ReplaceAll(text, botOpenID, "")
	}
	return strings.TrimSpace(text)
}

func parsePost(raw, botOpenID string) (string, error) {
	var root map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &root); err != nil {
		return "", fmt.Errorf("解析 post 消息失败: %w", err)
	}
	// Feishu post content is either {zh_cn: {title, content}, ...} or
	// {title, content} directly.
	var body struct {
		Title   string            `json:"title"`
		Content [][]postParagraph `json:"content"`
	}
	if _, ok := root["content"]; ok {
		if err := json.Unmarshal([]byte(raw), &body); err != nil {
			return "", fmt.Errorf("解析 post 消息失败: %w", err)
		}
	} else {
		found := false
		for _, key := range []string{"zh_cn", "en_us", "ja_jp"} {
			if rawLocale, ok := root[key]; ok {
				if err := json.Unmarshal(rawLocale, &body); err == nil {
					found = true
				}
				break
			}
		}
		if !found {
			for _, rawLocale := range root {
				if json.Unmarshal(rawLocale, &body) == nil {
					break
				}
			}
		}
	}
	parts := []string{}
	if title := strings.TrimSpace(body.Title); title != "" {
		parts = append(parts, title)
	}
	for _, paragraph := range body.Content {
		var b strings.Builder
		for _, node := range paragraph {
			switch node.Tag {
			case "text", "a", "code":
				b.WriteString(node.Text)
			case "at":
				if node.Name != "" {
					b.WriteString("@" + node.Name)
				}
			case "img":
				b.WriteString("[图片]")
			case "media":
				b.WriteString("[媒体]")
			case "file":
				b.WriteString("[文件]")
			}
		}
		if line := strings.TrimSpace(b.String()); line != "" {
			parts = append(parts, line)
		}
	}
	return cleanMentionText(strings.Join(parts, "\n"), botOpenID), nil
}

type postParagraph struct {
	Tag  string `json:"tag"`
	Text string `json:"text"`
	Name string `json:"name"`
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}
