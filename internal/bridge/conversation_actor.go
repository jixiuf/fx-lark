package bridge

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"fx-lark/internal/card"
	"fx-lark/internal/fxsession"
	"fx-lark/internal/mcphttp"
	"fx-lark/internal/reply"
)

const maxQueuedOperations = 16

type actorPhase uint8

const (
	phaseIdle actorPhase = iota
	phaseAwaitingGap
	phaseRunning
	phaseStopping
	phaseRetiring
)

type turnToken struct {
	ID           uint64
	SessionEpoch uint64
}

type conversationSnapshot struct {
	Phase       actorPhase
	Busy        bool
	Queued      int
	ReplyTarget string
	Sender      string
	GapQID      string
	PlanKey     string
	Admin       bool
	FeishuMCP   bool
	Workspace   string
	SessionID   string
	Provider    string
	Model       string
}

type actorCommand struct {
	job   job
	reply chan commandAdmission
}

type commandAdmission struct {
	accepted bool
	action   string
	queued   int
	reason   string
}

type actorEventKind uint8

const (
	eventOperationDone actorEventKind = iota
	eventSteerDone
	eventStop
	eventGapReady
	eventGapAnswered
	eventGapResetDone
	eventPromptFinished
	eventQuestionRegister
)

type gapDecision uint8

const (
	gapContinue gapDecision = iota
	gapReset
	gapCancel
)

type gapState struct {
	qid      string
	cardID   string
	token    turnToken
	question card.QuestionCardState
	timer    *time.Timer
}

type gapReadyResult struct {
	cardID string
}

type promptOutcome struct {
	rep           *reply.Reply
	result        fxsession.PromptResult
	err           error
	autoResetNote string
}

type actorEvent struct {
	kind        actorEventKind
	token       turnToken
	job         job
	result      fxsession.SteerResult
	err         error
	reply       chan bool
	gapDecision gapDecision
	gapQID      string
	gapReady    gapReadyResult
	gapAnswer   string
	gapResponse chan map[string]any
	prompt      *promptOutcome
	question    *pendingQuestion
	questionAck chan error
}

type activeOperation struct {
	token         turnToken
	job           job
	ctx           context.Context
	cancel        context.CancelFunc
	steers        int
	operationDone bool
	prompt        *promptOutcome
	discardSteers bool
}

type conversationActor struct {
	bridge *Bridge
	conv   *conversation

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	commands     chan actorCommand
	urgent       chan actorEvent
	orphanPrompt chan *promptOutcome

	effects sync.WaitGroup

	phase        actorPhase
	sessionEpoch uint64
	nextTurnID   uint64
	active       *activeOperation
	gap          *gapState
	queue        []job

	snapshot atomic.Pointer[conversationSnapshot]
}

func newConversationActor(b *Bridge, conv *conversation) *conversationActor {
	ctx, cancel := context.WithCancel(b.rootCtx)
	a := &conversationActor{
		bridge:       b,
		conv:         conv,
		ctx:          ctx,
		cancel:       cancel,
		done:         make(chan struct{}),
		commands:     make(chan actorCommand),
		urgent:       make(chan actorEvent),
		orphanPrompt: make(chan *promptOutcome, 1),
		phase:        phaseIdle,
	}
	a.publishSnapshot()
	return a
}

func (a *conversationActor) run() {
	defer close(a.done)
	defer a.conv.sess.Close()

	for {
		// Completion, stop and steer results must not sit behind ordinary input.
		select {
		case event := <-a.urgent:
			a.handleEvent(event)
			continue
		default:
		}

		select {
		case event := <-a.urgent:
			a.handleEvent(event)
		case command := <-a.commands:
			a.handleCommand(command)
		case <-a.ctx.Done():
			a.retire()
			return
		}
	}
}

func (a *conversationActor) retire() {
	a.phase = phaseRetiring
	a.cancelGap("服务已停止")
	if a.active != nil {
		a.active.cancel()
	}
	a.cancel()
	a.publishSnapshot()
	a.effects.Wait()

	var outcome *promptOutcome
	if a.active != nil {
		outcome = a.active.prompt
	}
	if outcome == nil {
		select {
		case outcome = <-a.orphanPrompt:
		default:
		}
	}
	if outcome != nil && a.active != nil && a.active.job.msg != nil {
		a.bridge.finishPrompt(a.ctx, a.conv, a.active.job.msg, outcome)
	}
}

func (a *conversationActor) submit(ctx context.Context, j job) commandAdmission {
	command := actorCommand{job: j, reply: make(chan commandAdmission, 1)}
	select {
	case a.commands <- command:
	case <-ctx.Done():
		return commandAdmission{reason: ctx.Err().Error()}
	case <-a.done:
		return commandAdmission{reason: "conversation stopped"}
	}
	select {
	case result := <-command.reply:
		return result
	case <-a.done:
		return commandAdmission{reason: "conversation stopped"}
	}
}

func (a *conversationActor) tryIdleCheck() {
	command := actorCommand{job: job{kind: jobIdleReap}, reply: make(chan commandAdmission, 1)}
	select {
	case a.commands <- command:
	case <-a.done:
	default:
	}
}

func (a *conversationActor) stop(ctx context.Context) bool {
	reply := make(chan bool, 1)
	event := actorEvent{kind: eventStop, reply: reply}
	select {
	case a.urgent <- event:
	case <-ctx.Done():
		return false
	case <-a.done:
		return false
	}
	select {
	case stopped := <-reply:
		return stopped
	case <-ctx.Done():
		return false
	case <-a.done:
		return false
	}
}

func (a *conversationActor) answerGap(qid string, decision gapDecision, answer string, response chan map[string]any) bool {
	if a == nil {
		return false
	}
	event := actorEvent{kind: eventGapAnswered, gapQID: qid, gapDecision: decision, gapAnswer: answer, gapResponse: response}
	select {
	case a.urgent <- event:
		return true
	case <-a.done:
		return false
	case <-time.After(2 * time.Second):
		return false
	}
}

func (a *conversationActor) registerQuestion(ctx context.Context, p *pendingQuestion) error {
	ack := make(chan error, 1)
	event := actorEvent{kind: eventQuestionRegister, question: p, questionAck: ack}
	select {
	case a.urgent <- event:
	case <-ctx.Done():
		return ctx.Err()
	case <-a.done:
		return fmt.Errorf("conversation stopped")
	}
	select {
	case err := <-ack:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-a.done:
		return fmt.Errorf("conversation stopped")
	}
}

func (a *conversationActor) handleCommand(command actorCommand) {
	j := command.job
	if a.phase == phaseAwaitingGap {
		if j.kind == jobReset || j.kind == jobWorkspace {
			a.dropQueued("已被新会话命令取消。")
			a.cancelGap("已取消")
			if a.active != nil {
				a.active.cancel()
				a.active = nil
			}
			a.phase = phaseIdle
			a.begin(j)
			command.reply <- commandAdmission{accepted: true, action: "started"}
			return
		}
		if len(a.queue) >= maxQueuedOperations {
			command.reply <- commandAdmission{reason: "消息排队已满，请稍后再试。"}
			return
		}
		a.queue = append(a.queue, j)
		a.publishSnapshot()
		command.reply <- commandAdmission{accepted: true, action: "queued", queued: len(a.queue)}
		return
	}
	if j.kind == jobIdleReap {
		if a.active == nil && len(a.queue) == 0 {
			a.start(j)
		}
		command.reply <- commandAdmission{accepted: true, action: "idle-check"}
		return
	}

	if a.active == nil {
		a.begin(j)
		command.reply <- commandAdmission{accepted: true, action: "started"}
		return
	}

	if j.kind == jobReset || j.kind == jobWorkspace {
		a.dropQueued("已被新会话命令取消。")
		a.cancelGap("已取消")
		a.active.discardSteers = true
		a.active.cancel()
		a.conv.sess.Cancel()
		a.queue = append([]job{j}, a.queue...)
		a.phase = phaseStopping
		a.publishSnapshot()
		command.reply <- commandAdmission{accepted: true, action: "queued", queued: 0}
		return
	}
	if j.kind == jobPrompt {
		if pending := a.bridge.pendingForKey(a.conv.key); pending != nil {
			if len(a.queue) >= maxQueuedOperations {
				command.reply <- commandAdmission{reason: "消息排队已满，请稍后再试。"}
				return
			}
			a.queue = append(a.queue, j)
			a.publishSnapshot()
			command.reply <- commandAdmission{accepted: true, action: "queued", queued: len(a.queue)}
			return
		}

		runningKey, _ := a.conv.planKey.Load().(string)
		steerEligible := maySteer(j.plan, runningKey) && a.conv.sess.Status().Busy
		switch nextTurnAction(a.bridge.effectiveQueuePolicy(a.conv.chatID), steerEligible, len(a.queue) == 0) {
		case "steer":
			a.startSteer(j)
			command.reply <- commandAdmission{accepted: true, action: "steered"}
			return
		case "interrupt":
			a.phase = phaseStopping
			a.active.discardSteers = true
			a.active.cancel()
			a.conv.sess.Cancel()
			a.publishSnapshot()
		default:
		}
	}

	if len(a.queue) >= maxQueuedOperations {
		command.reply <- commandAdmission{reason: "消息排队已满，请稍后再试。"}
		return
	}
	a.queue = append(a.queue, j)
	a.publishSnapshot()
	command.reply <- commandAdmission{accepted: true, action: "queued", queued: len(a.queue)}
}

func (a *conversationActor) begin(j job) {
	a.nextTurnID++
	ctx, cancel := context.WithCancel(a.ctx)
	a.active = &activeOperation{
		token:  turnToken{ID: a.nextTurnID, SessionEpoch: a.sessionEpoch},
		job:    j,
		ctx:    ctx,
		cancel: cancel,
	}
	if j.kind == jobPrompt && a.bridge.sessionGapExceeded(a.conv, j.msg) && !a.bridge.cfg.SessionGapAutoResetForChat(j.msg.ChatID) {
		a.startGap()
		return
	}
	a.startActive()
}

func (a *conversationActor) start(j job) {
	a.nextTurnID++
	ctx, cancel := context.WithCancel(a.ctx)
	active := &activeOperation{
		token:  turnToken{ID: a.nextTurnID, SessionEpoch: a.sessionEpoch},
		job:    j,
		ctx:    ctx,
		cancel: cancel,
	}
	a.active = active
	a.startActive()
}

func (a *conversationActor) startActive() {
	active := a.active
	if active == nil {
		return
	}
	a.phase = phaseRunning
	a.publishSnapshot()

	a.effects.Add(1)
	go func() {
		defer a.effects.Done()
		err := a.runOperation(active)
		if active.job.kind != jobPrompt {
			a.emit(actorEvent{kind: eventOperationDone, token: active.token, job: active.job, err: err})
		}
	}()
}

func (a *conversationActor) startGap() {
	active := a.active
	if active == nil || active.job.msg == nil {
		return
	}
	sec := a.bridge.cfg.SessionGapAskSecForChat(active.job.msg.ChatID)
	state := &gapState{
		qid:   mcphttp.RandomToken(),
		token: active.token,
		question: card.QuestionCardState{
			Header:       "新会话",
			Question:     fmt.Sprintf("距离上一条消息已超过 %s，是否开启新会话？", gapHumanized(sec)),
			Options:      []string{"开启新会话", "继续当前会话"},
			Descriptions: []string{"清空上下文后处理本条消息", "沿用现有上下文"},
			Total:        1, Status: card.QuestionOpen,
		},
	}
	a.gap = state
	a.phase = phaseAwaitingGap
	a.bridge.registerGap(state.qid, a)
	a.publishSnapshot()

	a.effects.Add(1)
	go func() {
		defer a.effects.Done()
		cardID, err := a.bridge.sendGapCard(active.ctx, active.job.msg.MessageID, state)
		if !a.emit(actorEvent{kind: eventGapReady, token: active.token, err: err, gapReady: gapReadyResult{cardID: cardID}}) && cardID != "" {
			cancelled := card.QuestionCardState{Question: "会话选择已结束。", Status: card.QuestionCancelled, Note: "已取消"}
			a.bridge.updateGapCard(cardID, cancelled, "")
		}
	}()
}

func (a *conversationActor) runOperation(active *activeOperation) error {
	j := active.job
	switch j.kind {
	case jobPrompt:
		a.bridge.touchActivity(a.conv)
		a.bridge.applyCapabilities(a.conv, j.plan)
		note := ""
		if a.bridge.sessionGapExceeded(a.conv, j.msg) && a.bridge.cfg.SessionGapAutoResetForChat(j.msg.ChatID) {
			if err := a.bridge.resetConversationSession(active.ctx, a.conv); err != nil {
				a.bridge.logger.Printf("[%s] auto-reset fx session after gap failed: %v", a.conv.key, err)
			} else {
				note = fmt.Sprintf("\n\n🔄 已自动开启新会话（距上一条消息超过 %s）。", gapHumanized(a.bridge.cfg.SessionGapAskSecForChat(j.msg.ChatID)))
			}
		}
		outcome := a.bridge.runPrompt(active.ctx, a.conv, j.msg, j.text, note)
		if !a.emit(actorEvent{kind: eventPromptFinished, token: active.token, job: j, prompt: outcome}) {
			select {
			case a.orphanPrompt <- outcome:
			default:
				a.bridge.finishPrompt(active.ctx, a.conv, j.msg, outcome)
			}
		}
		return nil
	case jobReset:
		a.bridge.touchActivity(a.conv)
		a.bridge.applyCapabilities(a.conv, j.plan)
		if err := a.bridge.resetConversationSession(active.ctx, a.conv); err != nil {
			a.bridge.replyText(j.msg.MessageID, "已结束旧会话，但新建 fx 会话失败："+err.Error())
			return err
		}
		a.bridge.replyResetDone(a.conv, j.msg)
	case jobWorkspace:
		a.bridge.touchActivity(a.conv)
		a.bridge.applyCapabilities(a.conv, j.plan)
		a.conv.sess.Reset(active.ctx)
		a.conv.sess.SetWorkspace(j.workspace)
		reply := fmt.Sprintf("已切换工作区：%s\n下一条消息将使用新工作区并创建新会话。", j.workspace)
		if hint := a.bridge.topicHint(j.msg); hint != "" {
			reply += "\n" + hint
		}
		a.bridge.replyTextAuto(active.ctx, j.msg, reply)
	case jobConfig:
		a.bridge.applyCapabilities(a.conv, j.plan)
		a.bridge.applyConfigSwitch(a.conv, j.msg, j.configID, j.value)
	case jobIdleReap:
		a.bridge.reapIfIdle(a.conv)
	}
	return nil
}

func (a *conversationActor) startSteer(j job) {
	active := a.active
	if active == nil {
		return
	}
	active.steers++
	a.effects.Add(1)
	go func() {
		defer a.effects.Done()
		result, submitted, err := a.bridge.runSteer(active.ctx, a.conv, j.msg, j.text)
		if !submitted && err == nil {
			err = errSteerNotSubmitted
		}
		a.emit(actorEvent{kind: eventSteerDone, token: active.token, job: j, result: result, err: err})
	}()
}

func (a *conversationActor) emit(event actorEvent) bool {
	select {
	case a.urgent <- event:
		return true
	case <-a.done:
		return false
	case <-a.ctx.Done():
		return false
	}
}

func (a *conversationActor) handleEvent(event actorEvent) {
	switch event.kind {
	case eventStop:
		stopped := a.active != nil || len(a.queue) > 0
		a.dropQueued("已停止。")
		awaitingGap := a.phase == phaseAwaitingGap
		if a.gap != nil {
			a.cancelGap("已停止")
			stopped = true
		}
		if a.active != nil {
			a.phase = phaseStopping
			a.active.discardSteers = true
			a.active.cancel()
			a.conv.sess.Cancel()
			if awaitingGap {
				a.finishActive()
			} else {
				a.publishSnapshot()
			}
		}
		if a.bridge.cancelPendingForConversation(a.conv.key, "已停止") {
			stopped = true
		}
		if event.reply != nil {
			event.reply <- stopped
		}
	case eventQuestionRegister:
		err := fmt.Errorf("no active user message to reply to")
		if a.phase != phaseStopping && a.phase != phaseRetiring && a.conv.replyTarget() != "" {
			err = a.bridge.registerPending(event.question)
		}
		if event.questionAck != nil {
			event.questionAck <- err
		}
	case eventGapReady:
		if a.gap == nil || a.active == nil || event.token != a.gap.token {
			if event.gapReady.cardID != "" {
				cancelled := card.QuestionCardState{Question: "会话选择已结束。", Status: card.QuestionCancelled, Note: "已取消"}
				a.updateGapCardAsync(event.gapReady.cardID, cancelled, "")
			}
			return
		}
		if event.err != nil {
			a.bridge.logger.Printf("[%s] session gap card failed: %v; continuing current session", a.conv.key, event.err)
			a.resolveGap(gapContinue, "继续当前会话", nil)
			return
		}
		a.gap.cardID = event.gapReady.cardID
		timeout := time.Duration(a.bridge.cfg.QuestionTimeoutSec) * time.Second
		if timeout <= 0 {
			timeout = 10 * time.Minute
		}
		token := a.gap.token
		qid := a.gap.qid
		a.gap.timer = time.AfterFunc(timeout, func() {
			a.emit(actorEvent{kind: eventGapAnswered, token: token, gapDecision: gapContinue, gapAnswer: "继续当前会话"})
		})
		a.bridge.debugf("session gap card open key=%s qid=%s", a.conv.key, qid)
	case eventGapAnswered:
		if a.gap == nil || a.active == nil || (event.gapQID != "" && event.gapQID != a.gap.qid) {
			if event.gapResponse != nil {
				event.gapResponse <- nil
			}
			return
		}
		if event.token.ID != 0 && event.token != a.gap.token {
			return
		}
		a.resolveGap(event.gapDecision, event.gapAnswer, event.gapResponse)
	case eventGapResetDone:
		if a.active == nil || event.token != a.active.token {
			return
		}
		if event.err != nil {
			a.bridge.logger.Printf("[%s] reset fx session after gap failed: %v", a.conv.key, event.err)
		} else {
			a.sessionEpoch++
			a.active.token.SessionEpoch = a.sessionEpoch
		}
		a.startActive()
	case eventPromptFinished:
		if a.active == nil || event.token != a.active.token {
			return
		}
		a.active.prompt = event.prompt
		a.active.operationDone = true
		if a.active.steers == 0 {
			a.finishPrompt()
		}
	case eventOperationDone:
		if a.active == nil || event.token != a.active.token {
			a.bridge.debugf("stale conversation operation ignored key=%s turn=%d epoch=%d", a.conv.key, event.token.ID, event.token.SessionEpoch)
			return
		}
		if event.job.kind == jobReset || event.job.kind == jobWorkspace {
			a.sessionEpoch++
		}
		a.active.operationDone = true
		if a.active.steers > 0 {
			a.publishSnapshot()
			return
		}
		a.finishActive()
	case eventSteerDone:
		if a.active == nil || event.token != a.active.token {
			// The steer belongs to a turn that already finished. fx may still
			// report it dropped (the turn ended before absorbing it) — dropping
			// the message here would silently lose user input. Re-queue it as a
			// normal prompt unless it was genuinely absorbed or discarded by a
			// barrier.
			if a.active != nil && !a.active.discardSteers &&
				event.err == nil && event.result.Delivery != "dropped" {
				a.bridge.debugf("stale steer result ignored key=%s turn=%d epoch=%d", a.conv.key, event.token.ID, event.token.SessionEpoch)
				return
			}
			if a.active != nil && a.active.discardSteers {
				a.bridge.debugf("stale steer result discarded key=%s turn=%d epoch=%d", a.conv.key, event.token.ID, event.token.SessionEpoch)
				return
			}
			if event.err == nil && event.result.Delivery == "dropped" || event.err != nil {
				if len(a.queue) < maxQueuedOperations {
					a.queue = append(a.queue, event.job)
					a.publishSnapshot()
					a.bridge.logger.Printf("[%s] stale steer requeued for %s (delivery=%q err=%v)", a.conv.key, event.job.msg.MessageID, event.result.Delivery, event.err)
					return
				}
				a.bridge.replyText(event.job.msg.MessageID, "消息排队已满，请稍后再试。")
				return
			}
			a.bridge.debugf("stale steer result ignored key=%s turn=%d epoch=%d", a.conv.key, event.token.ID, event.token.SessionEpoch)
			return
		}
		if a.active.steers > 0 {
			a.active.steers--
		}
		if a.active.discardSteers {
			if a.active.operationDone && a.active.steers == 0 {
				if a.active.prompt != nil {
					a.finishPrompt()
				} else {
					a.finishActive()
				}
			}
			return
		}
		if event.err == nil && event.result.Delivery != "dropped" {
			a.bridge.reactMessage(event.job.msg.MessageID, "DONE")
		} else if event.result.Delivery == "dropped" || event.err == errSteerNotSubmitted || errors.Is(event.err, context.Canceled) {
			// fx rejected the steer before absorbing it (or never received it),
			// so the message was NOT consumed by the turn: queue it as a normal
			// prompt instead of asking the user to retype it.
			if len(a.queue) < maxQueuedOperations {
				a.queue = append(a.queue, event.job)
				a.publishSnapshot()
			} else {
				a.bridge.replyText(event.job.msg.MessageID, "消息排队已满，请稍后再试。")
			}
		} else {
			a.bridge.logger.Printf("[%s] steer delivery unknown for %s: %v", a.conv.key, event.job.msg.MessageID, event.err)
			a.bridge.replyText(event.job.msg.MessageID, "这条消息已尝试并入当前处理，但未能确认是否送达。为避免重复执行，未自动重试；如结果未包含它，请重新发送。")
		}
		if a.active.operationDone && a.active.steers == 0 {
			if a.active.prompt != nil {
				a.finishPrompt()
			} else {
				a.finishActive()
			}
		}
	}
}

func (a *conversationActor) dropQueued(note string) {
	queued := a.queue
	a.queue = nil
	var messageIDs []string
	for _, j := range queued {
		if j.msg != nil && j.msg.MessageID != "" {
			messageIDs = append(messageIDs, j.msg.MessageID)
		}
	}
	if len(messageIDs) == 0 {
		return
	}
	a.effects.Add(1)
	go func() {
		defer a.effects.Done()
		for _, messageID := range messageIDs {
			a.bridge.replyText(messageID, note)
		}
	}()
}

func (a *conversationActor) updateGapCardAsync(messageID string, state card.QuestionCardState, qid string) {
	if messageID == "" {
		return
	}
	a.effects.Add(1)
	go func() {
		defer a.effects.Done()
		a.bridge.updateGapCard(messageID, state, qid)
	}()
}

func (a *conversationActor) cancelGap(note string) {
	if a.gap == nil {
		return
	}
	state := a.gap
	if state.timer != nil {
		state.timer.Stop()
	}
	a.bridge.unregisterGap(state.qid, a)
	a.gap = nil
	final := state.question
	final.Status = card.QuestionCancelled
	final.Note = note
	a.updateGapCardAsync(state.cardID, final, state.qid)
}

func (a *conversationActor) resolveGap(decision gapDecision, answer string, response chan map[string]any) {
	if a.gap == nil || a.active == nil {
		return
	}
	state := a.gap
	if state.timer != nil {
		state.timer.Stop()
	}
	a.bridge.unregisterGap(state.qid, a)
	a.gap = nil
	final := state.question
	final.Status = card.QuestionAnswered
	final.Answer = answer
	finalCard := card.BuildQuestionCard(final, state.qid)
	if response != nil {
		response <- finalCard
	} else {
		a.updateGapCardAsync(state.cardID, final, state.qid)
	}
	if decision == gapCancel {
		a.active.cancel()
		a.finishActive()
		return
	}
	if decision == gapReset {
		a.phase = phaseRunning
		a.publishSnapshot()
		active := a.active
		a.effects.Add(1)
		go func() {
			defer a.effects.Done()
			err := a.bridge.resetConversationSession(active.ctx, a.conv)
			a.emit(actorEvent{kind: eventGapResetDone, token: active.token, err: err})
		}()
		return
	}
	a.startActive()
}

func (a *conversationActor) finishPrompt() {
	if a.active == nil || a.active.prompt == nil {
		return
	}
	active := a.active
	outcome := active.prompt
	a.effects.Add(1)
	go func() {
		defer a.effects.Done()
		a.bridge.finishPrompt(active.ctx, a.conv, active.job.msg, outcome)
		a.emit(actorEvent{kind: eventOperationDone, token: active.token, job: active.job})
	}()
	active.prompt = nil
	active.operationDone = false
}

func (a *conversationActor) finishActive() {
	if a.active == nil {
		return
	}
	a.active.cancel()
	a.active = nil
	a.phase = phaseIdle
	a.startNext()
}

func (a *conversationActor) startNext() {
	if a.active != nil || len(a.queue) == 0 {
		a.publishSnapshot()
		return
	}
	next := a.queue[0]
	copy(a.queue, a.queue[1:])
	a.queue = a.queue[:len(a.queue)-1]
	a.start(next)
}

func (a *conversationActor) publishSnapshot() {
	status := a.conv.sess.Status()
	planKey, _ := a.conv.planKey.Load().(string)
	snapshot := &conversationSnapshot{
		Phase:     a.phase,
		Busy:      a.active != nil,
		Queued:    len(a.queue),
		PlanKey:   planKey,
		Admin:     a.conv.admin.Load(),
		FeishuMCP: a.conv.feishuMCP.Load(),
		Workspace: status.Workspace,
		SessionID: status.SessionID,
		Provider:  status.Provider,
		Model:     status.Model,
	}
	if a.gap != nil {
		snapshot.GapQID = a.gap.qid
	}
	if a.active != nil && a.active.job.msg != nil {
		snapshot.ReplyTarget = a.active.job.msg.MessageID
		snapshot.Sender = a.active.job.msg.SenderOpenID
	}
	a.snapshot.Store(snapshot)
}

func (a *conversationActor) status() conversationSnapshot {
	if snapshot := a.snapshot.Load(); snapshot != nil {
		return *snapshot
	}
	return conversationSnapshot{}
}

var errSteerNotSubmitted = fmt.Errorf("steer was not submitted")

func actorSubmitContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, 5*time.Second)
}
