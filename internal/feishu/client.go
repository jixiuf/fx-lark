package feishu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Client is a small raw-HTTP Feishu/Lark OpenAPI client, covering tenant token
// acquisition, message replies/patches and the CardKit streaming-card API.
type Client struct {
	appID     string
	appSecret string
	baseURL   string
	http      *http.Client

	mu        sync.Mutex
	token     string
	tokenExp  time.Time
	botOpenID string

	sentMu    sync.RWMutex
	sentTexts map[string]string
}

func NewClient(appID, appSecret, baseURL string) *Client {
	return &Client{
		appID:     appID,
		appSecret: appSecret,
		baseURL:   strings.TrimRight(baseURL, "/"),
		http:      &http.Client{Timeout: 30 * time.Second},
		sentTexts: make(map[string]string),
	}
}

// RememberSentText records the plain text of an interactive card or message
// sent by this bridge, so quoting that card can resolve its real content
// instead of the client placeholder returned by the message API.
func (c *Client) RememberSentText(messageID, text string) {
	text = strings.TrimSpace(text)
	if messageID == "" || text == "" {
		return
	}
	c.sentMu.Lock()
	if len(c.sentTexts) >= 2000 {
		c.sentTexts = make(map[string]string)
	}
	c.sentTexts[messageID] = text
	c.sentMu.Unlock()
}

// SentText returns the cached text of a message sent by this bridge.
func (c *Client) SentText(messageID string) (string, bool) {
	if messageID == "" {
		return "", false
	}
	c.sentMu.RLock()
	text, ok := c.sentTexts[messageID]
	c.sentMu.RUnlock()
	return text, ok
}

// ChatInfo is the subset of chat metadata exposed to prompts.
type ChatInfo struct {
	ChatID           string
	Name             string
	ChatMode         string
	GroupMessageType string
}

// GetChat fetches chat metadata such as its display name and message form.
func (c *Client) GetChat(ctx context.Context, chatID string) (*ChatInfo, error) {
	path := "/open-apis/im/v1/chats/" + url.PathEscape(chatID)
	raw, err := c.doAPI(ctx, http.MethodGet, path, nil, true)
	if err != nil {
		return nil, err
	}
	var resp struct {
		ChatID           string `json:"chat_id"`
		Name             string `json:"name"`
		ChatMode         string `json:"chat_mode"`
		GroupMessageType string `json:"group_message_type"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("parse chat %s: %w", chatID, err)
	}
	return &ChatInfo{
		ChatID:           chatID,
		Name:             resp.Name,
		ChatMode:         resp.ChatMode,
		GroupMessageType: resp.GroupMessageType,
	}, nil
}

type apiEnvelope struct {
	Code int             `json:"code"`
	Msg  string          `json:"msg"`
	Data json.RawMessage `json:"data"`
}

func (c *Client) Token(ctx context.Context) (string, error) {
	c.mu.Lock()
	if c.token != "" && time.Now().Before(c.tokenExp.Add(-time.Minute)) {
		token := c.token
		c.mu.Unlock()
		return token, nil
	}
	c.mu.Unlock()

	body := map[string]string{"app_id": c.appID, "app_secret": c.appSecret}
	raw, err := c.postJSON(ctx, http.MethodPost, "/open-apis/auth/v3/tenant_access_token/internal", body, "")
	if err != nil {
		return "", err
	}
	var resp struct {
		Code              int    `json:"code"`
		Msg               string `json:"msg"`
		TenantAccessToken string `json:"tenant_access_token"`
		Expire            int    `json:"expire"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return "", fmt.Errorf("parse token response: %w", err)
	}
	if resp.Code != 0 || resp.TenantAccessToken == "" {
		return "", fmt.Errorf("tenant_access_token failed: code=%d msg=%s", resp.Code, resp.Msg)
	}
	expire := resp.Expire
	if expire <= 0 {
		expire = 7200
	}
	c.mu.Lock()
	c.token = resp.TenantAccessToken
	c.tokenExp = time.Now().Add(time.Duration(expire) * time.Second)
	c.mu.Unlock()
	return resp.TenantAccessToken, nil
}

// BotOpenID fetches and caches the bot's own open_id.
func (c *Client) BotOpenID(ctx context.Context) (string, error) {
	c.mu.Lock()
	if c.botOpenID != "" {
		id := c.botOpenID
		c.mu.Unlock()
		return id, nil
	}
	c.mu.Unlock()

	raw, err := c.doAPI(ctx, http.MethodGet, "/open-apis/bot/v3/info", nil, true)
	if err != nil {
		return "", err
	}
	var resp struct {
		Bot struct {
			OpenID string `json:"open_id"`
		} `json:"bot"`
		Data struct {
			Bot struct {
				OpenID string `json:"open_id"`
			} `json:"bot"`
			OpenID string `json:"open_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return "", fmt.Errorf("parse bot info: %w", err)
	}
	id := resp.Bot.OpenID
	if id == "" {
		id = resp.Data.Bot.OpenID
	}
	if id == "" {
		id = resp.Data.OpenID
	}
	if id == "" {
		return "", fmt.Errorf("bot/v3/info missing open_id")
	}
	c.mu.Lock()
	c.botOpenID = id
	c.mu.Unlock()
	return id, nil
}

// FetchedMessage is a message returned by the get-message API. For
// merge_forward messages, the API also returns the nested sub-messages, which
// are assembled into Children (preserving API order).
type FetchedMessage struct {
	MessageID      string
	MsgType        string
	Content        string
	Deleted        bool
	UpperMessageID string
	Children       []FetchedMessage
}

type rawMessageItem struct {
	MessageID      string `json:"message_id"`
	MsgType        string `json:"msg_type"`
	Deleted        bool   `json:"deleted"`
	UpperMessageID string `json:"upper_message_id"`
	Body           struct {
		Content string `json:"content"`
	} `json:"body"`
}

func (item rawMessageItem) fetched() FetchedMessage {
	return FetchedMessage{
		MessageID:      item.MessageID,
		MsgType:        item.MsgType,
		Content:        item.Body.Content,
		Deleted:        item.Deleted,
		UpperMessageID: item.UpperMessageID,
	}
}

// GetMessage fetches one message's type and content. It is used to resolve
// the quoted message referenced by parent_id/root_id and to expand
// merge_forward messages, since Feishu message receive events do not include
// the quoted message body.
func (c *Client) GetMessage(ctx context.Context, messageID string) (*FetchedMessage, error) {
	path := "/open-apis/im/v1/messages/" + url.PathEscape(messageID)
	raw, err := c.doAPI(ctx, http.MethodGet, path, nil, true)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Items []rawMessageItem `json:"items"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("parse message %s: %w", messageID, err)
	}
	if len(resp.Items) == 0 {
		return nil, fmt.Errorf("message %s not found", messageID)
	}

	type node struct {
		msg      FetchedMessage
		children []*node
	}
	nodes := make([]*node, 0, len(resp.Items))
	byID := make(map[string]*node, len(resp.Items))
	var requested *node
	for _, item := range resp.Items {
		n := &node{msg: item.fetched()}
		nodes = append(nodes, n)
		if item.MessageID != "" {
			byID[item.MessageID] = n
		}
		if item.MessageID == messageID {
			requested = n
		}
	}
	root := requested
	if root == nil {
		for _, n := range nodes {
			if n.msg.MsgType == "merge_forward" {
				root = n
				break
			}
		}
	}
	if root == nil {
		root = nodes[0]
	}
	for _, n := range nodes {
		if n == root {
			continue
		}
		parent := byID[n.msg.UpperMessageID]
		if parent == nil || parent == n {
			parent = root
		}
		parent.children = append(parent.children, n)
	}
	seen := make(map[*node]bool, len(nodes))
	var convert func(*node) FetchedMessage
	convert = func(n *node) FetchedMessage {
		seen[n] = true
		out := n.msg
		for _, child := range n.children {
			if seen[child] {
				continue
			}
			out.Children = append(out.Children, convert(child))
		}
		return out
	}
	result := convert(root)
	return &result, nil
}

// ThreadMessage is one message inside a topic/reply thread, from the
// thread-container message listing (chronological, oldest first).
type ThreadMessage struct {
	MessageID  string
	RootID     string
	ParentID   string
	MsgType    string
	Content    string
	SenderID   string
	SenderType string
	CreateTime int64 // milliseconds
	Deleted    bool
}

// ListThreadMessages lists every message of a topic/reply thread, oldest
// first, following page tokens (capped at 200 items).
func (c *Client) ListThreadMessages(ctx context.Context, threadID string) ([]ThreadMessage, error) {
	var out []ThreadMessage
	pageToken := ""
	for {
		query := url.Values{}
		query.Set("container_id_type", "thread")
		query.Set("container_id", threadID)
		query.Set("sort_type", "ByCreateTimeAsc")
		query.Set("page_size", "50")
		if pageToken != "" {
			query.Set("page_token", pageToken)
		}
		raw, err := c.doAPI(ctx, http.MethodGet, "/open-apis/im/v1/messages?"+query.Encode(), nil, true)
		if err != nil {
			return nil, err
		}
		var resp struct {
			Items []struct {
				rawMessageItem
				RootID     string `json:"root_id"`
				ParentID   string `json:"parent_id"`
				CreateTime string `json:"create_time"`
				Sender     struct {
					ID         string `json:"id"`
					SenderType string `json:"sender_type"`
				} `json:"sender"`
			} `json:"items"`
			HasMore   bool   `json:"has_more"`
			PageToken string `json:"page_token"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			return nil, fmt.Errorf("parse thread %s messages: %w", threadID, err)
		}
		for _, item := range resp.Items {
			createTime, _ := strconv.ParseInt(item.CreateTime, 10, 64)
			out = append(out, ThreadMessage{
				MessageID:  item.MessageID,
				RootID:     item.RootID,
				ParentID:   item.ParentID,
				MsgType:    item.MsgType,
				Content:    item.Body.Content,
				SenderID:   item.Sender.ID,
				SenderType: item.Sender.SenderType,
				CreateTime: createTime,
				Deleted:    item.Deleted,
			})
		}
		if !resp.HasMore || resp.PageToken == "" || len(out) >= 200 {
			return out, nil
		}
		pageToken = resp.PageToken
	}
}

// GetThreadRootMessage fetches the first (root) message of a Feishu thread.
func (c *Client) GetThreadRootMessage(ctx context.Context, threadID string) (*FetchedMessage, error) {
	query := url.Values{}
	query.Set("container_id_type", "thread")
	query.Set("container_id", threadID)
	query.Set("sort_type", "ByCreateTimeAsc")
	query.Set("page_size", "1")
	raw, err := c.doAPI(ctx, http.MethodGet, "/open-apis/im/v1/messages?"+query.Encode(), nil, true)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Items []rawMessageItem `json:"items"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("parse thread %s messages: %w", threadID, err)
	}
	if len(resp.Items) == 0 {
		return nil, fmt.Errorf("thread %s has no messages", threadID)
	}
	info := resp.Items[0].fetched()
	return &info, nil
}

const maxResourceBytes = 20 << 20

// GetMessageResource downloads a message resource (image/file) and returns
// its bytes and MIME type.
func (c *Client) GetMessageResource(ctx context.Context, messageID, fileKey, resourceType string) ([]byte, string, error) {
	token, err := c.Token(ctx)
	if err != nil {
		return nil, "", err
	}
	query := url.Values{}
	query.Set("type", resourceType)
	path := "/open-apis/im/v1/messages/" + url.PathEscape(messageID) +
		"/resources/" + url.PathEscape(fileKey) + "?" + query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResourceBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(raw) > maxResourceBytes {
		return nil, "", fmt.Errorf("message resource %s too large", fileKey)
	}
	contentType := strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0])
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("get resource %s: http %d: %s", fileKey, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if strings.Contains(strings.ToLower(contentType), "application/json") {
		var env apiEnvelope
		if json.Unmarshal(raw, &env) == nil && (env.Code != 0 || env.Msg != "") {
			return nil, "", fmt.Errorf("get resource %s: code=%d msg=%s", fileKey, env.Code, env.Msg)
		}
	}
	if contentType == "" || contentType == "application/octet-stream" {
		contentType = http.DetectContentType(raw)
	}
	return raw, contentType, nil
}

// AddReaction adds an emoji reaction to a message (used as a "received" ack).
func (c *Client) AddReaction(ctx context.Context, messageID, emojiType string) error {
	path := "/open-apis/im/v1/messages/" + url.PathEscape(messageID) + "/reactions"
	body := map[string]any{
		"reaction_type": map[string]any{"emoji_type": emojiType},
	}
	_, err := c.doAPI(ctx, http.MethodPost, path, body, true)
	return err
}

// Reply sends a message replying to messageID and returns the new message id.
func (c *Client) Reply(ctx context.Context, messageID, msgType, content string) (string, error) {
	return c.reply(ctx, messageID, msgType, content, false)
}

// ReplyInThread replies like Reply but with reply_in_thread=true, which asks
// Feishu to present the reply as a new topic anchored on the target message
// (创建话题). Groups that do not support topics reject it; callers should fall
// back to Reply on error.
func (c *Client) ReplyInThread(ctx context.Context, messageID, msgType, content string) (string, error) {
	return c.reply(ctx, messageID, msgType, content, true)
}

func (c *Client) reply(ctx context.Context, messageID, msgType, content string, inThread bool) (string, error) {
	path := "/open-apis/im/v1/messages/" + url.PathEscape(messageID) + "/reply"
	body := map[string]any{
		"msg_type": msgType,
		"content":  content,
	}
	if inThread {
		body["reply_in_thread"] = true
	}
	raw, err := c.doAPI(ctx, http.MethodPost, path, body, true)
	if err != nil {
		return "", err
	}
	var resp struct {
		MessageID string `json:"message_id"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return "", fmt.Errorf("parse reply response: %w", err)
	}
	if resp.MessageID == "" {
		return "", fmt.Errorf("reply response missing message_id")
	}
	return resp.MessageID, nil
}

// Send creates a message for receiveID and returns the new message id.
// receiveIDType is "open_id" (p2p to a user) or "chat_id" (into a chat).
func (c *Client) Send(ctx context.Context, receiveIDType, receiveID, msgType, content string) (string, error) {
	if receiveIDType != "open_id" && receiveIDType != "chat_id" {
		return "", fmt.Errorf("unsupported receive_id_type: %s", receiveIDType)
	}
	path := "/open-apis/im/v1/messages?receive_id_type=" + url.QueryEscape(receiveIDType)
	body := map[string]any{
		"receive_id": receiveID,
		"msg_type":   msgType,
		"content":    content,
	}
	raw, err := c.doAPI(ctx, http.MethodPost, path, body, true)
	if err != nil {
		return "", err
	}
	var resp struct {
		MessageID string `json:"message_id"`
	}
	_ = json.Unmarshal(raw, &resp)
	return resp.MessageID, nil
}

// SendAsUser sends a message with a user access token, so Feishu attributes it
// to that user instead of the bot. The bot then receives it as a normal user
// message event.
func (c *Client) SendAsUser(ctx context.Context, userToken, receiveIDType, receiveID, msgType, content string) (string, error) {
	if receiveIDType != "open_id" && receiveIDType != "chat_id" {
		return "", fmt.Errorf("unsupported receive_id_type: %s", receiveIDType)
	}
	if userToken == "" {
		return "", fmt.Errorf("empty user access token")
	}
	path := "/open-apis/im/v1/messages?receive_id_type=" + url.QueryEscape(receiveIDType)
	body := map[string]any{
		"receive_id": receiveID,
		"msg_type":   msgType,
		"content":    content,
	}
	raw, err := c.doAPIWithToken(ctx, http.MethodPost, path, body, userToken)
	if err != nil {
		return "", err
	}
	var resp struct {
		MessageID string `json:"message_id"`
	}
	_ = json.Unmarshal(raw, &resp)
	return resp.MessageID, nil
}

// ReplyAsUser replies to a message with a user access token, so Feishu
// attributes the reply to that user instead of the bot.
func (c *Client) ReplyAsUser(ctx context.Context, userToken, messageID, msgType, content string) (string, error) {
	if userToken == "" {
		return "", fmt.Errorf("empty user access token")
	}
	path := "/open-apis/im/v1/messages/" + url.PathEscape(messageID) + "/reply"
	body := map[string]any{
		"msg_type": msgType,
		"content":  content,
	}
	raw, err := c.doAPIWithToken(ctx, http.MethodPost, path, body, userToken)
	if err != nil {
		return "", err
	}
	var resp struct {
		MessageID string `json:"message_id"`
	}
	_ = json.Unmarshal(raw, &resp)
	return resp.MessageID, nil
}

// PatchMessage updates the content of a message previously sent by the bot.
func (c *Client) PatchMessage(ctx context.Context, messageID, content string) error {
	path := "/open-apis/im/v1/messages/" + url.PathEscape(messageID)
	body := map[string]any{"content": content}
	_, err := c.doAPI(ctx, http.MethodPatch, path, body, true)
	return err
}

// DeleteMessage recalls a message previously sent by the bot. Answered
// question cards are cleaned up this way once their content has been merged
// into the running turn's streaming card.
func (c *Client) DeleteMessage(ctx context.Context, messageID string) error {
	path := "/open-apis/im/v1/messages/" + url.PathEscape(messageID)
	_, err := c.doAPI(ctx, http.MethodDelete, path, nil, true)
	return err
}

// CreateCard creates a CardKit card and returns its card_id.
func (c *Client) CreateCard(ctx context.Context, card map[string]any) (string, error) {
	cardJSON, err := json.Marshal(card)
	if err != nil {
		return "", err
	}
	body := map[string]any{
		"type": "card_json",
		"data": string(cardJSON),
	}
	raw, err := c.doAPI(ctx, http.MethodPost, "/open-apis/cardkit/v1/cards", body, true)
	if err != nil {
		return "", err
	}
	var resp struct {
		CardID string `json:"card_id"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return "", fmt.Errorf("parse create card: %w", err)
	}
	if resp.CardID == "" {
		return "", fmt.Errorf("create card: missing card_id")
	}
	return resp.CardID, nil
}

// ReplyCard replies to messageID with an existing CardKit card entity.
func (c *Client) ReplyCard(ctx context.Context, messageID, cardID string) (string, error) {
	content, err := json.Marshal(map[string]any{
		"type": "card",
		"data": map[string]any{"card_id": cardID},
	})
	if err != nil {
		return "", err
	}
	return c.Reply(ctx, messageID, "interactive", string(content))
}

// ReplyCardInThread replies with a card and asks Feishu to present the reply
// as a new topic (reply_in_thread=true).
func (c *Client) ReplyCardInThread(ctx context.Context, messageID, cardID string) (string, error) {
	content, err := json.Marshal(map[string]any{
		"type": "card",
		"data": map[string]any{"card_id": cardID},
	})
	if err != nil {
		return "", err
	}
	return c.reply(ctx, messageID, "interactive", string(content), true)
}

// PutElementContent pushes the full streaming text of one CardKit card
// markdown element (element ids: "content", "content_2", …).
func (c *Client) PutElementContent(ctx context.Context, cardID, elementID, text string, seq int) error {
	path := "/open-apis/cardkit/v1/cards/" + url.PathEscape(cardID) + "/elements/" + url.PathEscape(elementID) + "/content"
	body := map[string]any{
		"content":  text,
		"sequence": seq,
		"uuid":     fmt.Sprintf("%s_%d", cardID, seq),
	}
	_, err := c.doAPI(ctx, http.MethodPut, path, body, true)
	return err
}

// CloseCardStreaming disables streaming_mode and sets a summary.
func (c *Client) CloseCardStreaming(ctx context.Context, cardID, summary string, seq int) error {
	settings, err := json.Marshal(map[string]any{
		"config": map[string]any{
			"streaming_mode": false,
			"summary":        map[string]any{"content": summary},
		},
	})
	if err != nil {
		return err
	}
	path := "/open-apis/cardkit/v1/cards/" + url.PathEscape(cardID) + "/settings"
	body := map[string]any{
		"settings": string(settings),
		"sequence": seq,
		"uuid":     fmt.Sprintf("c_%s_%d", cardID, seq),
	}
	_, err = c.doAPI(ctx, http.MethodPatch, path, body, true)
	return err
}

// UpdateCard replaces the whole CardKit card content.
func (c *Client) UpdateCard(ctx context.Context, cardID string, card map[string]any, seq int) error {
	cardJSON, err := json.Marshal(card)
	if err != nil {
		return err
	}
	body := map[string]any{
		"card": map[string]any{
			"type": "card_json",
			"data": string(cardJSON),
		},
		"sequence": seq,
		"uuid":     fmt.Sprintf("u_%s_%d", cardID, seq),
	}
	path := "/open-apis/cardkit/v1/cards/" + url.PathEscape(cardID)
	_, err = c.doAPI(ctx, http.MethodPut, path, body, true)
	return err
}

func (c *Client) doAPI(ctx context.Context, method, path string, body any, auth bool) (json.RawMessage, error) {
	token := ""
	if auth {
		var err error
		token, err = c.Token(ctx)
		if err != nil {
			return nil, err
		}
	}
	return c.doAPIWithToken(ctx, method, path, body, token)
}

// doAPIWithToken calls the API with an explicit bearer token. A user access
// token sends messages as that user instead of the bot.
func (c *Client) doAPIWithToken(ctx context.Context, method, path string, body any, token string) (json.RawMessage, error) {
	raw, err := c.postJSON(ctx, method, path, body, token)
	if err != nil {
		return nil, err
	}
	var env apiEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("%s %s: parse response: %w", method, path, err)
	}
	if env.Code != 0 {
		return nil, &APIError{Method: method, Path: path, Code: env.Code, Msg: env.Msg}
	}
	if len(env.Data) > 0 {
		return env.Data, nil
	}
	return raw, nil
}

// APIError is a Feishu OpenAPI error envelope with its numeric code, so
// callers branch on specific codes instead of matching message text.
type APIError struct {
	Method string
	Path   string
	Code   int
	Msg    string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("%s %s: code=%d msg=%s", e.Method, e.Path, e.Code, e.Msg)
}

// Feishu CardKit error codes for a card whose streaming mode has ended:
// 200850 is the client-side streaming timeout, 300309 the explicit refusal
// of element pushes once the stream is closed.
const (
	codeStreamingTimeout = 200850
	codeStreamingClosed  = 300309
)

// IsStreamingClosed reports whether err is CardKit refusing an element push
// because the card's streaming mode ended. Callers then fall back to
// full-card updates.
func IsStreamingClosed(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	return apiErr.Code == codeStreamingTimeout || apiErr.Code == codeStreamingClosed
}

func (c *Client) postJSON(ctx context.Context, method, path string, body any, bearer string) ([]byte, error) {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d for %s: %s", resp.StatusCode, path, strings.TrimSpace(string(raw)))
	}
	return raw, nil
}
