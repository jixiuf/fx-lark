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

// Surface identifies the first message successfully sent for a reply turn.
// InThread reports the actual send mode, not merely the requested mode: it is
// false when reply_in_thread failed and the message used a plain fallback.
type Surface struct {
	MessageID string
	InThread  bool
}

type Reply struct {
	client    *feishu.Client
	replyTo   string
	key       string
	runID     string
	streaming bool
	inThread  bool
	logf      func(format string, args ...any)

	surfaceMu        sync.Mutex
	surface          *Surface
	surfaceCallbacks []func(Surface)

	mu sync.Mutex
	// runs holds the streamed text; blocks[i] is a fixed segment (receipt
	// note + images) rendered between runs[i] and runs[i+1]. With no block
	// inserted there is exactly one run, matching the original single-element
	// card. Pointers because strings.Builder must not be copied once written
	// to, and growing the slice reallocates.
	runs        []*strings.Builder
	blocks      []card.Block
	cardID      string
	sentMsgID   string
	startFailed bool

	streamMu sync.Mutex
	seq      int
	lastSent map[string]string // element id -> last pushed markdown
	allSent  string            // last full-card content push (full-card mode)
	// fullCard switches the card from per-element streaming pushes to
	// full-card updates. Set when CardKit refuses element pushes (streaming
	// closed) or when a block layout was committed: CardKit does not register
	// elements added by an update as push targets ("not find elementID"), so
	// the multi-element layout can only be kept current as a whole.
	fullCard bool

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
		runs:      []*strings.Builder{{}},
		lastSent:  map[string]string{},
	}
}

// OnSurface invokes callback when the first message for this turn has been
// successfully sent. Registration is safe before, during, or after Start and
// Finish; a late callback runs immediately with the recorded result.
func (r *Reply) OnSurface(callback func(Surface)) {
	if callback == nil {
		return
	}
	r.surfaceMu.Lock()
	if r.surface == nil {
		r.surfaceCallbacks = append(r.surfaceCallbacks, callback)
		r.surfaceMu.Unlock()
		return
	}
	surface := *r.surface
	r.surfaceMu.Unlock()
	callback(surface)
}

// Surface returns the first successfully sent message for this turn. The
// boolean is false until a send succeeds.
func (r *Reply) Surface() (Surface, bool) {
	r.surfaceMu.Lock()
	defer r.surfaceMu.Unlock()
	if r.surface == nil {
		return Surface{}, false
	}
	return *r.surface, true
}

func (r *Reply) publishSurface(messageID string, replyInThread bool) {
	if messageID == "" {
		return
	}
	r.surfaceMu.Lock()
	if r.surface != nil {
		r.surfaceMu.Unlock()
		return
	}
	surface := Surface{MessageID: messageID, InThread: replyInThread}
	r.surface = &surface
	callbacks := append([]func(Surface){}, r.surfaceCallbacks...)
	r.surfaceCallbacks = nil
	r.surfaceMu.Unlock()
	for _, callback := range callbacks {
		callback(surface)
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
	replyInThread := false
	if r.inThread {
		// Ask Feishu to create a topic with this reply; fall back to a plain
		// reply when the chat does not support topics.
		msgID, err = r.client.ReplyCardInThread(startCtx, r.replyTo, cardID)
		if err != nil {
			r.logf("reply_in_thread card failed, falling back: %v", err)
			msgID, err = r.client.ReplyCard(startCtx, r.replyTo, cardID)
		} else {
			replyInThread = true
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
	r.publishSurface(msgID, replyInThread)
}

func (r *Reply) markStartFailed(err error) {
	r.logf("cardkit start failed, falling back to final card: %v", err)
	r.mu.Lock()
	r.startFailed = true
	r.mu.Unlock()
}

// Append adds streamed assistant text deltas to the last run: above any
// inserted block while none exists, below the newest one afterwards.
func (r *Reply) Append(delta string) {
	if delta == "" {
		return
	}
	r.mu.Lock()
	r.runs[len(r.runs)-1].WriteString(delta)
	r.mu.Unlock()
}

// InsertBlock pins a block (receipt note + body) at the current end of the
// stream: everything streamed so far stays above the block, and later output
// lands below it — the block never drifts with the stream. The layout is
// pushed first and only committed to the stream state once CardKit accepted
// it; a rejected update keeps the receipt inline in the stream instead.
// Committing switches the card to full-card updates (see fullCard).
func (r *Reply) InsertBlock(block card.Block) {
	if strings.TrimSpace(block.Note) == "" && strings.TrimSpace(block.Body) == "" {
		return
	}
	runs, cardID, failed := r.snapshotRuns()
	if failed || cardID == "" {
		return
	}
	r.mu.Lock()
	blocks := append(append([]card.Block(nil), r.blocks...), block)
	r.mu.Unlock()

	if r.pushLayout(cardID, runs, blocks) {
		r.commitBlocks(blocks, strings.Join(runs, "\n\n"))
		return
	}
	// The layout was rejected: keep the receipt inline so it stays visible
	// and every later push targets the existing element.
	r.Append("\n\n" + strings.TrimSpace(block.Note))
	if body := strings.TrimSpace(block.Body); body != "" {
		r.Append("\n\n" + body)
	}
	r.Append("\n\n")
}

// pushLayout pushes a running card for the given runs and blocks (as a
// non-streaming card: full-card mode) and reports whether CardKit accepted
// it. The sequence is reserved under the streaming lock and only advanced on
// success, so a concurrent element push keeps its ordering.
func (r *Reply) pushLayout(cardID string, runs []string, blocks []card.Block) bool {
	cardJSON := buildRunCard(card.StatusRunning, "", runs, blocks, r.key, r.runID, false)
	r.streamMu.Lock()
	seq := r.seq + 1
	r.streamMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := r.client.UpdateCard(ctx, cardID, cardJSON, seq); err != nil {
		r.logf("card block update failed: %v", err)
		return false
	}
	r.streamMu.Lock()
	r.seq = seq
	r.streamMu.Unlock()
	return true
}

// commitBlocks makes the pushed layout the stream state: later Append calls
// land in the new trailing run, below the block, and the card moves to
// full-card updates because the new element is not a push target.
func (r *Reply) commitBlocks(blocks []card.Block, joined string) {
	r.mu.Lock()
	r.blocks = blocks
	r.runs = append(r.runs, &strings.Builder{})
	r.mu.Unlock()
	r.streamMu.Lock()
	r.fullCard = true
	r.allSent = joined
	r.streamMu.Unlock()
}

// snapshotRuns copies the streamed text per run.
func (r *Reply) snapshotRuns() ([]string, string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	runs := make([]string, len(r.runs))
	for i, run := range r.runs {
		runs[i] = run.String()
	}
	return runs, r.cardID, r.startFailed
}

// flatten joins the runs for text-only consumers (sent-text memory, summary,
// final-text length comparison).
func (r *Reply) flatten() string {
	runs, _, _ := r.snapshotRuns()
	return strings.Join(runs, "\n\n")
}

// buildCard assembles the card for the current runs/blocks layout.
func (r *Reply) buildCard(status, note string, runs []string) map[string]any {
	r.mu.Lock()
	blocks := append([]card.Block(nil), r.blocks...)
	r.mu.Unlock()
	return buildRunCard(status, note, runs, blocks, r.key, r.runID, r.streaming)
}

// buildRunCard renders each run as markdown and assembles the card.
func buildRunCard(status, note string, runs []string, blocks []card.Block, key, runID string, streaming bool) map[string]any {
	rendered := make([]string, len(runs))
	for i, run := range runs {
		rendered[i] = card.RenderMarkdown(run)
	}
	return card.BuildRunCard(status, note, rendered, blocks, key, runID, streaming, 50, 1)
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
			runs, cardID, failed := r.snapshotRuns()
			if failed || cardID == "" {
				continue
			}
			r.streamMu.Lock()
			if r.fullCard {
				// CardKit closed streaming for this card (timeout): content
				// pushes are refused, so keep the card current with full-card
				// updates instead.
				r.pushRunsUpdateLocked(cardID, runs, "cardkit live update failed")
				r.streamMu.Unlock()
				continue
			}
			for i, run := range runs {
				rendered := card.RenderMarkdown(run)
				if rendered == "" || rendered == r.lastSent[card.ElementID(i)] {
					continue
				}
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				seq := r.seq + 1
				err := r.client.PutElementContent(ctx, cardID, card.ElementID(i), rendered, seq)
				cancel()
				if err != nil {
					r.logf("cardkit content update failed: %v", err)
					// A closed or timed-out stream refuses every element
					// push; switch this card to full-card updates.
					if feishu.IsStreamingClosed(err) {
						r.fullCard = true
						r.pushRunsUpdateLocked(cardID, runs, "cardkit live update failed")
					}
					continue
				}
				r.seq = seq
				r.lastSent[card.ElementID(i)] = rendered
			}
			r.streamMu.Unlock()
		}
	}
}

// pushRunsUpdateLocked replaces the whole card with the current runs and
// blocks. Caller holds streamMu; used when element pushes are refused
// (streaming closed) so content still renders for the rest of the turn.
func (r *Reply) pushRunsUpdateLocked(cardID string, runs []string, logCtx string) {
	joined := strings.Join(runs, "\n\n")
	if joined == r.allSent {
		return
	}
	cardJSON := r.buildCard(card.StatusRunning, "", runs)
	seq := r.seq + 1
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := r.client.UpdateCard(ctx, cardID, cardJSON, seq); err != nil {
		r.logf(logCtx+": %v", err)
		return
	}
	r.seq = seq
	r.allSent = joined
}

// Finish closes the reply with the final text and status. status is one of
// card.StatusDone, card.StatusStopped or card.StatusFailed.
func (r *Reply) Finish(ctx context.Context, finalText, status, note string) {
	text := r.flatten()
	if finalText != "" && (strings.TrimSpace(text) == "" || len(finalText) >= len(text)) {
		// The final text wins outright: drop the block layout so the reply is
		// one clean element.
		r.mu.Lock()
		r.runs = []*strings.Builder{{}}
		r.runs[0].WriteString(finalText)
		r.blocks = nil
		r.mu.Unlock()
		text = finalText
	}
	if strings.TrimSpace(text) == "" && status == card.StatusDone {
		r.mu.Lock()
		r.runs[0].WriteString("（无内容）")
		r.mu.Unlock()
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

	runs, cardID, startFailed := r.snapshotRuns()
	if r.streaming && cardID != "" && !startFailed {
		if r.finishStreaming(ctx, cardID, runs, status, note) {
			return
		}
	}
	r.finishPlain(ctx, text, status, note)
}

func (r *Reply) finishStreaming(ctx context.Context, cardID string, runs []string, status, note string) bool {
	r.streamMu.Lock()
	closed := r.fullCard

	// Push every run's final content once more so nothing buffered is lost.
	pushed := true
	if !closed {
		for i, run := range runs {
			rendered := card.RenderMarkdown(run)
			if rendered == "" || rendered == r.lastSent[card.ElementID(i)] {
				continue
			}
			finalCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			seq := r.seq + 1
			err := r.client.PutElementContent(finalCtx, cardID, card.ElementID(i), rendered, seq)
			cancel()
			if err != nil {
				r.logf("cardkit final content failed: %v", err)
				if r.lastSent[card.ElementID(i)] == "" {
					pushed = false
				}
				if feishu.IsStreamingClosed(err) {
					r.fullCard = true
					closed = true
				}
				continue
			}
			r.seq = seq
			r.lastSent[card.ElementID(i)] = rendered
		}
	}
	r.streamMu.Unlock()
	if !pushed {
		return false
	}

	// Let clients finish printing buffered characters before switching off
	// streaming mode.
	select {
	case <-time.After(250 * time.Millisecond):
	case <-ctx.Done():
	}

	summary := strings.Join(strings.Fields(firstRunes(r.flatten(), 50)), " ")
	if summary == "" {
		summary = "fx"
	}
	if !closed {
		closeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		r.streamMu.Lock()
		r.seq++
		seq := r.seq
		r.streamMu.Unlock()
		err := r.client.CloseCardStreaming(closeCtx, cardID, summary, seq)
		cancel()
		if err != nil {
			r.logf("cardkit close streaming failed: %v", err)
		}
	}

	// The final full-card update also carries the block layout; if CardKit
	// rejects it, retry once without blocks (notes flattened into the text) so
	// the turn's content still renders instead of freezing on the card.
	r.finishCardUpdate(ctx, cardID, r.buildCard(status, note, runs))
	return true
}

// finishCardUpdate pushes the final card; when the update is rejected it
// retries once without the block layout (notes flattened into the text) so
// the turn's content still renders.
func (r *Reply) finishCardUpdate(ctx context.Context, cardID string, finalCard map[string]any) {
	updateCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	r.streamMu.Lock()
	r.seq++
	seq := r.seq
	r.streamMu.Unlock()
	err := r.client.UpdateCard(updateCtx, cardID, finalCard, seq)
	cancel()
	if err == nil {
		return
	}
	r.logf("cardkit final card update failed: %v", err)
	plain := buildRunCard(card.StatusDone, "", r.flattenWithNotes(), nil, r.key, r.runID, false)
	r.streamMu.Lock()
	r.seq++
	seq = r.seq
	r.streamMu.Unlock()
	plainCtx, plainCancel := context.WithTimeout(ctx, 15*time.Second)
	defer plainCancel()
	if err := r.client.UpdateCard(plainCtx, cardID, plain, seq); err != nil {
		r.logf("cardkit plain final card failed: %v", err)
	}
}

// flattenWithNotes joins the runs with each block's note and body as plain
// text, for the no-block fallback card.
func (r *Reply) flattenWithNotes() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for i, run := range r.runs {
		out = append(out, run.String())
		if i < len(r.blocks) {
			if n := strings.TrimSpace(r.blocks[i].Note); n != "" {
				out = append(out, n)
			}
			if bd := strings.TrimSpace(r.blocks[i].Body); bd != "" {
				out = append(out, bd)
			}
		}
	}
	return out
}

func (r *Reply) finishPlain(ctx context.Context, text, status, note string) {
	runs, _, _ := r.snapshotRuns()
	finalCard := r.buildCard(status, note, runs)
	encoded, err := json.Marshal(finalCard)
	if err == nil {
		replyCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		msgID, inThread, replyErr := r.sendCardReply(replyCtx, string(encoded))
		cancel()
		if replyErr == nil {
			r.publishSurface(msgID, inThread)
			r.client.RememberSentText(msgID, text)
			return
		}
		err = replyErr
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
		msgID, inThread, sendErr := r.sendTextReply(replyCtx, string(content))
		cancel()
		if sendErr != nil {
			r.logf("reply text failed: %v", sendErr)
			return
		}
		r.publishSurface(msgID, inThread)
		r.client.RememberSentText(msgID, chunk)
	}
}

// sendCardReply replies with an interactive card; when the reply targets a
// topic creation (inThread), it first tries reply_in_thread and falls back to
// a plain reply for chats that do not support topics. The boolean reports the
// actual send mode.
func (r *Reply) sendCardReply(ctx context.Context, encoded string) (string, bool, error) {
	if r.inThread {
		msgID, err := r.client.ReplyInThread(ctx, r.replyTo, "interactive", encoded)
		if err == nil {
			return msgID, true, nil
		}
		r.logf("reply_in_thread failed, falling back to plain reply: %v", err)
	}
	msgID, err := r.client.Reply(ctx, r.replyTo, "interactive", encoded)
	return msgID, false, err
}

func (r *Reply) sendTextReply(ctx context.Context, content string) (string, bool, error) {
	if r.inThread {
		msgID, err := r.client.ReplyInThread(ctx, r.replyTo, "text", content)
		if err == nil {
			return msgID, true, nil
		}
		r.logf("reply_in_thread failed, falling back to plain reply: %v", err)
	}
	msgID, err := r.client.Reply(ctx, r.replyTo, "text", content)
	return msgID, false, err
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
