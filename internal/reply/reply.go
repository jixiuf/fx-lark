// Package reply renders one agent turn to a Feishu message: a CardKit
// streaming card when enabled, or a single interactive card at completion.
package reply

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"fx-lark/internal/card"
	"fx-lark/internal/feishu"
)

type Reply struct {
	client    *feishu.Client
	replyTo   string
	key       string
	runID     string
	streaming bool
	inThread  bool
	logf      func(format string, args ...any)

	mu          sync.Mutex
	text        strings.Builder
	cardID      string
	sentMsgID   string
	startFailed bool

	streamMu sync.Mutex
	seq      int
	lastSent string

	tickCtx    context.Context
	tickCancel context.CancelFunc
	tickDone   chan struct{}
	tickOnce   sync.Once
}

func New(client *feishu.Client, replyTo, key, runID string, streaming bool, inThread bool, logf func(string, ...any)) *Reply {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &Reply{
		client:    client,
		replyTo:   replyTo,
		key:       key,
		runID:     runID,
		streaming: streaming,
		inThread:  inThread,
		logf:      logf,
	}
}

// Start creates the CardKit streaming card and replies with it immediately so
// the user sees a "回复中" card before the agent produces text.
func (r *Reply) Start(ctx context.Context) {
	if !r.streaming {
		return
	}
	startCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	initial := card.BuildCard(card.StatusRunning, "", "", r.key, r.runID, true, 50, 1)
	cardID, err := r.client.CreateCard(startCtx, initial)
	if err != nil {
		r.markStartFailed(err)
		return
	}
	r.mu.Lock()
	r.cardID = cardID
	r.mu.Unlock()
	var msgID string
	if r.inThread {
		// Ask Feishu to create a topic with this reply; fall back to a plain
		// reply when the chat does not support topics.
		msgID, err = r.client.ReplyCardInThread(startCtx, r.replyTo, cardID)
		if err != nil {
			r.logf("reply_in_thread card failed, falling back: %v", err)
			msgID, err = r.client.ReplyCard(startCtx, r.replyTo, cardID)
		}
	} else {
		msgID, err = r.client.ReplyCard(startCtx, r.replyTo, cardID)
	}
	if err != nil {
		r.markStartFailed(err)
		return
	}
	r.mu.Lock()
	r.sentMsgID = msgID
	r.mu.Unlock()
	r.logf("reply card streaming started: card=%s message=%s", cardID, msgID)

	r.tickCtx, r.tickCancel = context.WithCancel(context.Background())
	r.tickDone = make(chan struct{})
	go r.tick()
}

func (r *Reply) markStartFailed(err error) {
	r.logf("cardkit start failed, falling back to final card: %v", err)
	r.mu.Lock()
	r.startFailed = true
	r.mu.Unlock()
}

// Append adds streamed assistant text deltas.
func (r *Reply) Append(delta string) {
	if delta == "" {
		return
	}
	r.mu.Lock()
	r.text.WriteString(delta)
	r.mu.Unlock()
}

// AddImages replaces the card with a version that carries the given images as
// img elements (width-fit, aspect preserved) right after the content element.
// Content streaming keeps pushing to that same element afterwards, so the
// replacement is a one-shot full-card update between content pushes.
func (r *Reply) AddImages(keys []string) {
	if len(keys) == 0 {
		return
	}
	// Snapshot before taking streamMu: the streaming tick snapshots first and
	// then locks streamMu, so acquiring in the reverse order here could
	// deadlock.
	text, cardID, failed := r.snapshot()
	if failed || cardID == "" {
		return
	}
	cardJSON := card.BuildCard(card.StatusRunning, card.RenderMarkdown(text), "", r.key, r.runID, true, 50, 1)
	card.AddImages(cardJSON, keys)
	// Reserve the sequence under the streaming lock so the tick cannot claim
	// the same one, then run the update outside the lock: CardKit applies
	// updates in sequence order, so a content push racing this update still
	// lands last and wins.
	r.streamMu.Lock()
	seq := r.seq + 1
	r.seq = seq
	r.streamMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := r.client.UpdateCard(ctx, cardID, cardJSON, seq); err != nil {
		r.logf("card image elements update failed: %v", err)
	}
}

func (r *Reply) snapshot() (string, string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.text.String(), r.cardID, r.startFailed
}

func (r *Reply) tick() {
	defer close(r.tickDone)
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-r.tickCtx.Done():
			return
		case <-ticker.C:
			text, cardID, failed := r.snapshot()
			if failed || cardID == "" || text == "" {
				continue
			}
			rendered := card.RenderMarkdown(text)
			r.streamMu.Lock()
			if rendered == r.lastSent {
				r.streamMu.Unlock()
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			seq := r.seq + 1
			err := r.client.PutCardContent(ctx, cardID, rendered, seq)
			cancel()
			if err != nil {
				r.logf("cardkit content update failed: %v", err)
			} else {
				r.seq = seq
				r.lastSent = rendered
			}
			r.streamMu.Unlock()
		}
	}
}

// Finish closes the reply with the final text and status. status is one of
// card.StatusDone, card.StatusStopped or card.StatusFailed.
func (r *Reply) Finish(ctx context.Context, finalText, status, note string) {
	text, cardID, startFailed := r.snapshot()
	if finalText != "" && (strings.TrimSpace(text) == "" || len(finalText) >= len(text)) {
		r.mu.Lock()
		r.text.Reset()
		r.text.WriteString(finalText)
		r.mu.Unlock()
		text = finalText
	}
	if strings.TrimSpace(text) == "" && status == card.StatusDone {
		text = "（无内容）"
	}
	r.mu.Lock()
	msgID := r.sentMsgID
	r.mu.Unlock()
	if msgID != "" {
		r.client.RememberSentText(msgID, text)
	}

	// Stop the ticker first so no content PUT races with closing the stream.
	r.tickOnce.Do(func() {
		if r.tickCancel != nil {
			r.tickCancel()
		}
	})
	if r.tickDone != nil {
		select {
		case <-r.tickDone:
		case <-time.After(3 * time.Second):
		}
	}

	if r.streaming && cardID != "" && !startFailed {
		if r.finishStreaming(ctx, cardID, text, status, note) {
			return
		}
	}
	r.finishPlain(ctx, text, status, note)
}

func (r *Reply) finishStreaming(ctx context.Context, cardID, text, status, note string) bool {
	r.streamMu.Lock()
	defer r.streamMu.Unlock()

	rendered := card.RenderMarkdown(text)
	if rendered != "" && rendered != r.lastSent {
		finalCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		seq := r.seq + 1
		err := r.client.PutCardContent(finalCtx, cardID, rendered, seq)
		cancel()
		if err != nil {
			r.logf("cardkit final content failed: %v", err)
			if r.lastSent == "" {
				return false
			}
		} else {
			r.seq = seq
			r.lastSent = rendered
		}
	}

	// Let clients finish printing buffered characters before switching off
	// streaming mode.
	select {
	case <-time.After(250 * time.Millisecond):
	case <-ctx.Done():
	}

	summary := strings.Join(strings.Fields(firstRunes(text, 50)), " ")
	if summary == "" {
		summary = "fx"
	}
	closeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	r.seq++
	err := r.client.CloseCardStreaming(closeCtx, cardID, summary, r.seq)
	cancel()
	if err != nil {
		r.logf("cardkit close streaming failed: %v", err)
	}

	finalCard := card.BuildCard(status, card.RenderMarkdown(text), note, r.key, r.runID, false, 50, 1)
	updateCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	r.seq++
	err = r.client.UpdateCard(updateCtx, cardID, finalCard, r.seq)
	cancel()
	if err != nil {
		r.logf("cardkit final card update failed: %v", err)
	}
	return true
}

func (r *Reply) finishPlain(ctx context.Context, text, status, note string) {
	finalCard := card.BuildCard(status, card.RenderMarkdown(text), note, r.key, r.runID, false, 50, 1)
	encoded, err := json.Marshal(finalCard)
	if err == nil {
		replyCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		msgID, replyErr := r.sendCardReply(replyCtx, string(encoded))
		cancel()
		if replyErr == nil {
			r.client.RememberSentText(msgID, text)
			return
		}
	}
	r.logf("interactive card reply failed, falling back to text: %v", err)

	body := text
	if note != "" {
		if body != "" {
			body = note + "\n\n" + body
		} else {
			body = note
		}
	}
	if body == "" {
		body = "（无内容）"
	}
	for _, chunk := range splitRunes(body, 20000) {
		content, _ := json.Marshal(map[string]string{"text": chunk})
		replyCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		msgID, sendErr := r.sendTextReply(replyCtx, string(content))
		cancel()
		if sendErr != nil {
			r.logf("reply text failed: %v", sendErr)
			return
		}
		r.client.RememberSentText(msgID, chunk)
	}
}

// sendCardReply replies with an interactive card; when the reply targets a
// topic creation (inThread), it first tries reply_in_thread and falls back to
// a plain reply for chats that do not support topics.
func (r *Reply) sendCardReply(ctx context.Context, encoded string) (string, error) {
	if r.inThread {
		msgID, err := r.client.ReplyInThread(ctx, r.replyTo, "interactive", encoded)
		if err == nil {
			return msgID, nil
		}
		r.logf("reply_in_thread failed, falling back to plain reply: %v", err)
	}
	return r.client.Reply(ctx, r.replyTo, "interactive", encoded)
}

func (r *Reply) sendTextReply(ctx context.Context, content string) (string, error) {
	if r.inThread {
		msgID, err := r.client.ReplyInThread(ctx, r.replyTo, "text", content)
		if err == nil {
			return msgID, nil
		}
		r.logf("reply_in_thread failed, falling back to plain reply: %v", err)
	}
	return r.client.Reply(ctx, r.replyTo, "text", content)
}

func firstRunes(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n])
}

func splitRunes(s string, max int) []string {
	runes := []rune(s)
	if len(runes) <= max {
		return []string{s}
	}
	out := []string{}
	for len(runes) > 0 {
		cut := max
		if len(runes) < cut {
			cut = len(runes)
		}
		out = append(out, string(runes[:cut]))
		runes = runes[cut:]
	}
	return out
}
