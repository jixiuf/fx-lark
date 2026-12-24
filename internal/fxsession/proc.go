package fxsession

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ContentBlock is the text content of an agent or thought chunk update.
type ContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// SessionUpdate is the subset of ACP session/update payloads the bridge reads.
type SessionUpdate struct {
	SessionUpdate string `json:"sessionUpdate"`
	// MessageID identifies the agent message a chunk belongs to; fx starts a
	// new id when a different message begins (its own failure or summary
	// text), which is the only reliable paragraph boundary in the stream.
	MessageID  string       `json:"messageId"`
	Content    ContentBlock `json:"content"`
	ToolCallID string       `json:"toolCallId"`
	Title      string       `json:"title"`
	Status     string       `json:"status"`
	Severity   string       `json:"severity"`
}

type acpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type acpMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *acpError       `json:"error,omitempty"`
}

// Proc is one `fx acp` child process speaking JSON-RPC over stdio.
type Proc struct {
	fxBin     string
	workspace string
	mode      string
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	stdout    io.ReadCloser
	stderr    io.ReadCloser

	writeMu sync.Mutex
	nextID  atomic.Int64

	pendMu  sync.Mutex
	pending map[int64]chan acpMessage

	stateMu   sync.Mutex
	closed    bool
	finalized bool
	exitErr   error
	done      chan struct{}

	onUpdate func(SessionUpdate)
	onExit   func(error)

	stderrMu   sync.Mutex
	stderrTail []string

	debugf func(format string, args ...any)
}

// StartProc launches `fx acp` in workspace with the given permission mode and
// optional environment overrides (KEY=VALUE).
func StartProc(fxBin, workspace, mode string, extraEnv []string, debugf func(string, ...any)) (*Proc, error) {
	if debugf == nil {
		debugf = func(string, ...any) {}
	}
	args := []string{"acp"}
	switch mode {
	case "ask":
		args = append(args, "--ask")
	case "full-access":
		args = append(args, "--full-access")
	default:
		args = append(args, "--auto")
	}
	cmd := exec.Command(fxBin, args...)
	cmd.Dir = workspace
	cmd.Env = mergeEnv(os.Environ(), append([]string{"NO_COLOR=1"}, extraEnv...))
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start fx acp: %w", err)
	}
	p := &Proc{
		fxBin:     fxBin,
		workspace: workspace,
		mode:      mode,
		cmd:       cmd,
		stdin:     stdin,
		stdout:    stdout,
		stderr:    stderr,
		pending:   make(map[int64]chan acpMessage),
		done:      make(chan struct{}),
		debugf:    debugf,
	}
	go p.readStdout()
	go p.readStderr()
	go p.wait()
	return p, nil
}

func mergeEnv(base, overrides []string) []string {
	overrideKeys := make(map[string]struct{}, len(overrides))
	for _, entry := range overrides {
		if key, _, ok := strings.Cut(entry, "="); ok {
			overrideKeys[key] = struct{}{}
		}
	}
	out := make([]string, 0, len(base)+len(overrides))
	for _, entry := range base {
		key, _, ok := strings.Cut(entry, "=")
		if ok {
			if _, overridden := overrideKeys[key]; overridden {
				continue
			}
		}
		out = append(out, entry)
	}
	out = append(out, overrides...)
	return out
}

func (p *Proc) SetOnUpdate(fn func(SessionUpdate)) {
	p.stateMu.Lock()
	p.onUpdate = fn
	p.stateMu.Unlock()
}

func (p *Proc) SetOnExit(fn func(error)) {
	p.stateMu.Lock()
	p.onExit = fn
	p.stateMu.Unlock()
}

var errProcClosed = errors.New("fx acp process closed")

// writeLine writes one JSON-RPC frame. errProcClosed means no write was
// attempted; any other write error may have written a partial/complete frame.
func (p *Proc) writeLine(v any) error {
	encoded, err := json.Marshal(v)
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	p.stateMu.Lock()
	closed := p.closed
	p.stateMu.Unlock()
	if closed {
		return errProcClosed
	}
	_, err = p.stdin.Write(encoded)
	if err != nil {
		return fmt.Errorf("write to fx acp: %w", err)
	}
	return nil
}

// Request sends a JSON-RPC request and waits for its response.
func (p *Proc) Request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	raw, _, err := p.RequestWithSubmission(ctx, method, params)
	return raw, err
}

// RequestWithSubmission distinguishes requests known not to have been written
// from requests whose final delivery is unknown. submitted=false is safe to
// retry; submitted=true must not be retried solely because waiting failed.
func (p *Proc) RequestWithSubmission(ctx context.Context, method string, params any) (raw json.RawMessage, submitted bool, err error) {
	// Check cancellation before anything is sent: a cancelled steer must never
	// join a turn the actor has already discarded.
	select {
	case <-ctx.Done():
		return nil, false, ctx.Err()
	default:
	}
	id := p.nextID.Add(1)
	ch := make(chan acpMessage, 1)
	p.pendMu.Lock()
	if p.isClosed() {
		p.pendMu.Unlock()
		return nil, false, errProcClosed
	}
	p.pending[id] = ch
	p.pendMu.Unlock()
	defer func() {
		p.pendMu.Lock()
		delete(p.pending, id)
		p.pendMu.Unlock()
	}()

	p.debugf("acp -> %s (id=%d)", method, id)
	err = p.writeLine(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	})
	if err != nil {
		return nil, !errors.Is(err, errProcClosed), err
	}
	submitted = true
	select {
	case <-ctx.Done():
		// The frame is already out; delivery is unknown, not retryable.
		return nil, submitted, ctx.Err()
	case msg := <-ch:
		if msg.Error != nil {
			return nil, submitted, fmt.Errorf("%s: %s (code %d)", method, msg.Error.Message, msg.Error.Code)
		}
		if len(msg.Result) == 0 {
			return json.RawMessage("{}"), submitted, nil
		}
		return msg.Result, submitted, nil
	}
}

// Notify sends a JSON-RPC notification (no response expected).
func (p *Proc) Notify(method string, params any) error {
	p.debugf("acp -> %s (notification)", method)
	return p.writeLine(map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	})
}

func (p *Proc) isClosed() bool {
	p.stateMu.Lock()
	defer p.stateMu.Unlock()
	return p.closed
}

func (p *Proc) readStdout() {
	reader := bufio.NewReaderSize(p.stdout, 64*1024)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := strings.TrimSpace(string(line))
			if trimmed != "" {
				p.handleLine(trimmed)
			}
		}
		if err != nil {
			return
		}
	}
}

func (p *Proc) readStderr() {
	reader := bufio.NewReaderSize(p.stderr, 16*1024)
	for {
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			text := strings.TrimRight(line, "\r\n")
			if text != "" {
				p.stderrMu.Lock()
				p.stderrTail = append(p.stderrTail, text)
				if len(p.stderrTail) > 30 {
					p.stderrTail = p.stderrTail[len(p.stderrTail)-30:]
				}
				p.stderrMu.Unlock()
				p.debugf("fx stderr: %s", text)
			}
		}
		if err != nil {
			return
		}
	}
}

func (p *Proc) stderrText() string {
	p.stderrMu.Lock()
	defer p.stderrMu.Unlock()
	return strings.Join(p.stderrTail, "\n")
}

func (p *Proc) handleLine(line string) {
	var msg acpMessage
	if err := json.Unmarshal([]byte(line), &msg); err != nil {
		p.debugf("acp unparsable line: %s", line)
		return
	}
	hasID := len(msg.ID) > 0 && string(msg.ID) != "null"
	if msg.Method != "" {
		if hasID {
			go p.handleServerRequest(msg)
		} else {
			p.handleNotification(msg)
		}
		return
	}
	if !hasID {
		return
	}
	id, err := strconv.ParseInt(string(msg.ID), 10, 64)
	if err != nil {
		p.debugf("acp response with unknown id: %s", string(msg.ID))
		return
	}
	p.pendMu.Lock()
	ch, ok := p.pending[id]
	if ok {
		delete(p.pending, id)
	}
	p.pendMu.Unlock()
	if ok {
		ch <- msg
	}
}

func (p *Proc) handleNotification(msg acpMessage) {
	if msg.Method != "session/update" {
		p.debugf("acp notification %s", msg.Method)
		return
	}
	var params struct {
		SessionID string        `json:"sessionId"`
		Update    SessionUpdate `json:"update"`
	}
	if err := json.Unmarshal(msg.Params, &params); err != nil {
		return
	}
	p.stateMu.Lock()
	fn := p.onUpdate
	p.stateMu.Unlock()
	if fn != nil {
		fn(params.Update)
	}
}

func (p *Proc) handleServerRequest(msg acpMessage) {
	switch msg.Method {
	case "session/request_permission":
		var params struct {
			Options []struct {
				OptionID string `json:"optionId"`
				Kind     string `json:"kind"`
			} `json:"options"`
		}
		_ = json.Unmarshal(msg.Params, &params)
		optionID := ""
		for _, want := range []string{"allow_once", "allow_always"} {
			for _, opt := range params.Options {
				if opt.Kind == want || opt.OptionID == want {
					optionID = opt.OptionID
					break
				}
			}
			if optionID != "" {
				break
			}
		}
		if optionID == "" {
			for _, opt := range params.Options {
				if strings.HasPrefix(opt.Kind, "allow") || strings.HasPrefix(opt.OptionID, "allow") {
					optionID = opt.OptionID
					break
				}
			}
		}
		var result any
		if optionID != "" {
			result = map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": optionID}}
		} else {
			result = map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}
		}
		_ = p.writeLine(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": result})
	case "elicitation/create":
		_ = p.writeLine(map[string]any{
			"jsonrpc": "2.0",
			"id":      msg.ID,
			"result":  map[string]any{"action": "cancel"},
		})
	default:
		_ = p.writeLine(map[string]any{
			"jsonrpc": "2.0",
			"id":      msg.ID,
			"error":   map[string]any{"code": -32601, "message": "method not found: " + msg.Method},
		})
	}
}

func (p *Proc) wait() {
	err := p.cmd.Wait()
	p.finalize(err)
}

func (p *Proc) finalize(err error) {
	p.stateMu.Lock()
	if p.finalized {
		p.stateMu.Unlock()
		return
	}
	p.finalized = true
	p.closed = true
	p.exitErr = err
	onExit := p.onExit
	p.stateMu.Unlock()

	p.pendMu.Lock()
	for id, ch := range p.pending {
		delete(p.pending, id)
		ch <- acpMessage{Error: &acpError{Code: -32000, Message: "fx acp exited"}}
	}
	p.pendMu.Unlock()
	close(p.done)

	if onExit != nil {
		onExit(err)
	}
}

// Close ends the child process. It is safe to call more than once, and it is
// safe to call while the wait goroutine is running.
func (p *Proc) Close() {
	p.stateMu.Lock()
	p.closed = true
	p.stateMu.Unlock()
	_ = p.stdin.Close()
	select {
	case <-p.done:
		return
	case <-time.After(3 * time.Second):
	}
	if p.cmd.Process != nil {
		_ = p.cmd.Process.Kill()
	}
	select {
	case <-p.done:
	case <-time.After(2 * time.Second):
	}
}
