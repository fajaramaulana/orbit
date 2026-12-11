package telegram

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/fajaramaulana/orbit/internal/orchestrator"
)

// EngineHandle is the subset of orchestrator.Engine used by the Telegram bridge.
type EngineHandle interface {
	Repo() orchestrator.RepoInfo
	Snapshot() orchestrator.Snapshot
	Config() orchestrator.Config
	AddEventListener(fn func(orchestrator.Msg))
	AddTelegramAllowedChatID(chatID int64) error
	StartTask(task string) error
	RunDirectPrompt(mode orchestrator.ExecMode, prompt, modelOverride string) error
	Reply(text string) error
	FinishDiscovery() error
	Approve() error
	CancelPlan()
	RevisePlan(feedback string) error
	Interrupt() bool
	Info(l orchestrator.Level, format string, a ...any)
}

type outMsg struct {
	chatID      int64 // 0 = broadcast to all allowed_chat_ids
	text        string
	replyMarkup *InlineKeyboardMarkup
}

// Bridge connects an orchestrator Engine with the Telegram Bot API via long-polling.
type Bridge struct {
	eng    EngineHandle
	client *Client
	cfg    orchestrator.TelegramConfig

	mu           sync.Mutex
	allowed      map[int64]bool
	pairCode     string
	pairExpiry   time.Time
	lastState    string
	lastAwait    orchestrator.InputMode
	lastMarkdown string
	lastVerify   string
	warnedAPI    bool

	sendCh chan outMsg
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// NewBridge creates a Telegram bridge bound to eng. Pass nil post to use curl.
func NewBridge(eng EngineHandle, cfg orchestrator.TelegramConfig, post PostFunc) *Bridge {
	allowed := make(map[int64]bool, len(cfg.AllowedChatIDs))
	for _, id := range cfg.AllowedChatIDs {
		allowed[id] = true
	}
	if cfg.PollTimeoutSec <= 0 {
		cfg.PollTimeoutSec = 25
	}
	return &Bridge{
		eng:       eng,
		client:    NewClient(cfg.Token, post),
		cfg:       cfg,
		allowed:   allowed,
		lastState: "idle",
		sendCh:    make(chan outMsg, 32),
	}
}

// Start registers the engine event listener and starts sender & long-polling loops.
func (b *Bridge) Start(ctx context.Context) {
	runCtx, cancel := context.WithCancel(ctx)
	b.mu.Lock()
	b.cancel = cancel
	emptyAllowed := len(b.allowed) == 0
	b.mu.Unlock()

	b.eng.AddEventListener(b.OnEngineMsg)

	if emptyAllowed {
		code := b.StartPairing()
		b.eng.Info(orchestrator.LInfo, "📱 Telegram bridge aktif (allowed_chat_ids kosong) — kirim /pair %s ke bot Anda.", code)
	} else {
		b.eng.Info(orchestrator.LDim, "📱 Telegram bridge aktif (%d allowed chat).", len(b.cfg.AllowedChatIDs))
	}

	b.wg.Add(2)
	go func() {
		defer b.wg.Done()
		b.senderLoop(runCtx)
	}()
	go func() {
		defer b.wg.Done()
		b.pollLoop(runCtx)
	}()
}

// Stop stops the sender and long-polling loops.
func (b *Bridge) Stop() {
	b.mu.Lock()
	cancel := b.cancel
	b.cancel = nil
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	b.wg.Wait()
}

// StartPairing generates a one-time 6-character pairing code valid for 5 minutes.
func (b *Bridge) StartPairing() string {
	var buf [3]byte
	if _, err := rand.Read(buf[:]); err != nil {
		code := fmt.Sprintf("%06d", time.Now().UnixNano()%1000000)
		b.mu.Lock()
		b.pairCode = code
		b.pairExpiry = time.Now().Add(5 * time.Minute)
		b.mu.Unlock()
		return code
	}
	code := strings.ToUpper(hex.EncodeToString(buf[:]))
	b.mu.Lock()
	b.pairCode = code
	b.pairExpiry = time.Now().Add(5 * time.Minute)
	b.mu.Unlock()
	return code
}

// StatusSummary returns a human-readable summary for the TUI /telegram command.
func (b *Bridge) StatusSummary() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var ids []string
	for id := range b.allowed {
		ids = append(ids, fmt.Sprintf("%d", id))
	}
	allowedStr := "none"
	if len(ids) > 0 {
		allowedStr = strings.Join(ids, ", ")
	}
	pairInfo := ""
	if b.pairCode != "" && time.Now().Before(b.pairExpiry) {
		pairInfo = fmt.Sprintf(" · pair code: %s", b.pairCode)
	}
	return fmt.Sprintf("Telegram bridge: active · allowed_chat_ids=[%s]%s", allowedStr, pairInfo)
}

// SendTestMessage sends a test ping to all configured allowed_chat_ids.
func (b *Bridge) SendTestMessage(ctx context.Context) error {
	ids := b.allowedIDs()
	if len(ids) == 0 {
		return errors.New("allowed_chat_ids is empty; run /telegram pair first")
	}
	repo := b.eng.Repo()
	text := fmt.Sprintf("🛰️ orbit test ping\nRepo: %s (%s)", repoLabel(repo), repo.Branch)
	var firstErr error
	for _, id := range ids {
		if err := b.client.SendMessage(ctx, SendMessageRequest{ChatID: id, Text: text}); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// OnEngineMsg observes orchestrator events without blocking the engine.
func (b *Bridge) OnEngineMsg(m orchestrator.Msg) {
	switch ev := m.(type) {
	case orchestrator.MarkdownMsg:
		b.mu.Lock()
		b.lastMarkdown = strings.TrimSpace(ev.Body)
		b.mu.Unlock()
	case orchestrator.VerifyEndMsg:
		status := "PASS"
		if !ev.Result.OK() {
			status = "FAIL"
		}
		b.mu.Lock()
		b.lastVerify = fmt.Sprintf("%s: %s", ev.Result.Step.Name, status)
		b.mu.Unlock()
	case orchestrator.StatusMsg:
		b.handleStatusTransition(ev.Snap)
	}
}

func (b *Bridge) handleStatusTransition(snap orchestrator.Snapshot) {
	nextState := orchestrator.RuntimeState(snap)
	b.mu.Lock()
	prevState := b.lastState
	prevAwait := b.lastAwait
	lastMD := b.lastMarkdown
	lastVer := b.lastVerify
	b.lastState = nextState
	b.lastAwait = snap.Await
	b.mu.Unlock()

	if prevState == nextState && prevAwait == snap.Await {
		return
	}
	if nextState == "working" || nextState == "idle" {
		return
	}

	repo := b.eng.Repo()
	header := fmt.Sprintf("orbit [%s] (%s)", repoLabel(repo), snap.Phase)
	var msg outMsg

	switch nextState {
	case "waiting":
		switch snap.Await {
		case orchestrator.AwaitApproval:
			body := fmt.Sprintf("📋 %s\nPLAN siap direview (iter %d/%d).", header, snap.Iter, snap.MaxIter)
			if lastMD != "" {
				body += "\n\n" + lastMD
			}
			msg = outMsg{
				text: body,
				replyMarkup: &InlineKeyboardMarkup{
					InlineKeyboard: [][]InlineKeyboardButton{{
						{Text: "✅ Approve", CallbackData: "approve"},
						{Text: "❌ Cancel", CallbackData: "cancel"},
					}},
				},
			}
		case orchestrator.AwaitDiscovery:
			body := fmt.Sprintf("💬 %s\nMenunggu jawaban Discovery (atau kirim /done).", header)
			if lastMD != "" {
				body += "\n\n" + lastMD
			}
			msg = outMsg{text: body}
		default:
			return
		}
	case "done":
		body := fmt.Sprintf("✅ %s — Selesai!\nIter: %d/%d · Tokens: %d", header, snap.Iter, snap.MaxIter, snap.Tokens)
		if lastVer != "" {
			body += " · Verify: " + lastVer
		}
		if lastMD != "" {
			body += "\n\n" + lastMD
		}
		msg = outMsg{text: body}
	case "paused":
		reason := snap.PauseReason
		if reason == "" {
			reason = "paused"
		}
		msg = outMsg{text: fmt.Sprintf("⏸️ %s — Paused: %s", header, reason)}
	case "error":
		body := fmt.Sprintf("❌ %s — Error.", header)
		if snap.PauseReason != "" {
			body += " " + snap.PauseReason
		}
		if lastMD != "" {
			body += "\n\n" + lastMD
		}
		msg = outMsg{text: body}
	default:
		return
	}

	b.enqueue(msg)
}

func (b *Bridge) enqueue(msg outMsg) {
	select {
	case b.sendCh <- msg:
	default:
		// Non-blocking: drop if outbound queue is full.
	}
}

func (b *Bridge) senderLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case msg := <-b.sendCh:
			b.deliver(ctx, msg)
		}
	}
}

func (b *Bridge) deliver(ctx context.Context, msg outMsg) {
	var targets []int64
	if msg.chatID != 0 {
		targets = []int64{msg.chatID}
	} else {
		targets = b.allowedIDs()
	}
	for _, id := range targets {
		err := b.client.SendMessage(ctx, SendMessageRequest{
			ChatID:      id,
			Text:        msg.text,
			ReplyMarkup: msg.replyMarkup,
		})
		if err != nil {
			b.warnAPIOnce(err)
		}
	}
}

func (b *Bridge) pollLoop(ctx context.Context) {
	var offset int64
	for {
		if ctx.Err() != nil {
			return
		}
		updates, err := b.client.GetUpdates(ctx, offset, b.cfg.PollTimeoutSec)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			b.warnAPIOnce(err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
			continue
		}
		for _, u := range updates {
			if u.UpdateID >= offset {
				offset = u.UpdateID + 1
			}
			b.HandleUpdate(ctx, u)
		}
	}
}

// HandleUpdate processes a single Telegram Update (message or callback_query).
func (b *Bridge) HandleUpdate(ctx context.Context, u Update) {
	if u.CallbackQuery != nil {
		b.handleCallback(ctx, u.CallbackQuery)
		return
	}
	if u.Message == nil {
		return
	}
	chatID := u.Message.Chat.ID
	text := strings.TrimSpace(u.Message.Text)
	if text == "" {
		return
	}

	if strings.HasPrefix(text, "/pair") {
		b.handlePair(chatID, text)
		return
	}
	if !b.isAllowed(chatID) {
		return
	}

	switch {
	case text == "/status" || strings.HasPrefix(text, "/status@"):
		b.enqueue(outMsg{chatID: chatID, text: b.formatStatus()})
	case text == "/stop" || strings.HasPrefix(text, "/stop@"):
		if b.eng.Interrupt() {
			b.enqueue(outMsg{chatID: chatID, text: "🛑 Menghentikan proses aktif..."})
		} else {
			b.enqueue(outMsg{chatID: chatID, text: "ℹ️ Orbit sedang idle."})
		}
	case text == "/done" || strings.HasPrefix(text, "/done@"):
		if err := b.eng.FinishDiscovery(); err != nil {
			b.enqueue(outMsg{chatID: chatID, text: "⚠️ " + err.Error()})
		} else {
			b.enqueue(outMsg{chatID: chatID, text: "✅ Discovery selesai, menyusun SPEC & PLAN..."})
		}
	case text == "/help" || text == "/start" || strings.HasPrefix(text, "/help@") || strings.HasPrefix(text, "/start@"):
		b.enqueue(outMsg{chatID: chatID, text: "Perintah Telegram Orbit:\n• /status — cek status sesi\n• /stop — hentikan proses berjalan\n• /done — akhiri Discovery & buat PLAN\n• /pair <code> — pairing chat_id\n• Kirim teks langsung saat idle/discovery untuk prompt/balasan."})
	default:
		b.handlePromptText(chatID, text)
	}
}

func (b *Bridge) handlePair(chatID int64, text string) {
	fields := strings.Fields(text)
	if len(fields) < 2 {
		return
	}
	code := strings.TrimSpace(fields[1])

	b.mu.Lock()
	valid := b.pairCode != "" && time.Now().Before(b.pairExpiry) && strings.EqualFold(code, b.pairCode)
	if valid {
		b.pairCode = ""
		b.allowed[chatID] = true
	}
	b.mu.Unlock()

	if !valid {
		return
	}
	if err := b.eng.AddTelegramAllowedChatID(chatID); err != nil {
		b.eng.Info(orchestrator.LWarn, "Telegram pair save config failed: %v", err)
	}
	b.eng.Info(orchestrator.LSuccess, "📱 Telegram paired: chat_id=%d", chatID)
	b.enqueue(outMsg{chatID: chatID, text: fmt.Sprintf("✅ Paired! Chat ID %d ditambahkan ke allowed_chat_ids.", chatID)})
}

func (b *Bridge) handlePromptText(chatID int64, text string) {
	snap := b.eng.Snapshot()
	if snap.Busy {
		b.enqueue(outMsg{chatID: chatID, text: fmt.Sprintf("⏳ Orbit sedang sibuk (%s). Gunakan /status atau /stop.", snap.Phase)})
		return
	}
	var err error
	switch snap.Await {
	case orchestrator.AwaitDiscovery:
		err = b.eng.Reply(text)
	case orchestrator.AwaitApproval:
		low := strings.ToLower(strings.TrimSpace(text))
		switch low {
		case "y", "yes", "approve":
			err = b.eng.Approve()
			if err == nil {
				b.enqueue(outMsg{chatID: chatID, text: "✅ PLAN disetujui, memulai loop..."})
				return
			}
		case "c", "cancel":
			b.eng.CancelPlan()
			b.enqueue(outMsg{chatID: chatID, text: "❌ PLAN dibatalkan."})
			return
		default:
			err = b.eng.RevisePlan(text)
		}
	default:
		if snap.ExecMode == orchestrator.ModeLoop {
			err = b.eng.StartTask(text)
		} else {
			err = b.eng.RunDirectPrompt(snap.ExecMode, text, "")
		}
	}
	if err != nil {
		b.enqueue(outMsg{chatID: chatID, text: "⚠️ " + err.Error()})
		return
	}
	b.enqueue(outMsg{chatID: chatID, text: "🚀 Prompt dikirim ke Orbit."})
}

func (b *Bridge) handleCallback(ctx context.Context, cq *CallbackQuery) {
	if cq.Message == nil {
		return
	}
	chatID := cq.Message.Chat.ID
	if !b.isAllowed(chatID) {
		return
	}
	snap := b.eng.Snapshot()
	switch cq.Data {
	case "approve":
		_ = b.client.AnswerCallbackQuery(ctx, cq.ID, "Approving PLAN...")
		if snap.Await != orchestrator.AwaitApproval || snap.Busy {
			b.enqueue(outMsg{chatID: chatID, text: "ℹ️ Tidak ada PLAN yang menunggu approval."})
			return
		}
		if err := b.eng.Approve(); err != nil {
			b.enqueue(outMsg{chatID: chatID, text: "⚠️ " + err.Error()})
			return
		}
		b.enqueue(outMsg{chatID: chatID, text: "✅ PLAN disetujui, memulai loop..."})
	case "cancel":
		_ = b.client.AnswerCallbackQuery(ctx, cq.ID, "Cancelling PLAN...")
		if snap.Await != orchestrator.AwaitApproval || snap.Busy {
			b.enqueue(outMsg{chatID: chatID, text: "ℹ️ Tidak ada PLAN yang menunggu approval."})
			return
		}
		b.eng.CancelPlan()
		b.enqueue(outMsg{chatID: chatID, text: "❌ PLAN dibatalkan."})
	}
}

func (b *Bridge) formatStatus() string {
	snap := b.eng.Snapshot()
	repo := b.eng.Repo()
	state := orchestrator.RuntimeState(snap)
	var sb strings.Builder
	fmt.Fprintf(&sb, "📊 Status Orbit — %s (%s)\n", repoLabel(repo), repo.Branch)
	fmt.Fprintf(&sb, "State: %s | Phase: %s | Mode: %s\n", state, snap.Phase, snap.ExecMode)
	fmt.Fprintf(&sb, "Iter: %d/%d | Model: %s | Tokens: %d", snap.Iter, snap.MaxIter, snap.Model, snap.Tokens)
	if snap.Task != "" {
		fmt.Fprintf(&sb, "\nTask: %s", snap.Task)
	}
	return sb.String()
}

func (b *Bridge) isAllowed(chatID int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.allowed[chatID]
}

func (b *Bridge) allowedIDs() []int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	ids := make([]int64, 0, len(b.allowed))
	for id := range b.allowed {
		ids = append(ids, id)
	}
	return ids
}

func (b *Bridge) warnAPIOnce(err error) {
	b.mu.Lock()
	already := b.warnedAPI
	b.warnedAPI = true
	b.mu.Unlock()
	if !already {
		b.eng.Info(orchestrator.LWarn, "Telegram API warning (non-blocking): %v", err)
	}
}

func repoLabel(r orchestrator.RepoInfo) string {
	if r.Name != "" {
		return r.Name
	}
	return "orbit"
}
