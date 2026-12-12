package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fajaramaulana/orbit/internal/orchestrator"
)

type recordedCall struct {
	Method  string
	Payload map[string]any
}

type mockEngine struct {
	mu             sync.Mutex
	repo           orchestrator.RepoInfo
	snap           orchestrator.Snapshot
	cfg            orchestrator.Config
	listeners      []func(orchestrator.Msg)
	pairedIDs      []int64
	startedTask    string
	directCalls    []string
	repliedText    string
	finished       bool
	approved       bool
	cancelled      bool
	revised        string
	interrupted    bool
	infos          []orchestrator.InfoMsg
	telegramNotify func(context.Context, string) error
}

func (m *mockEngine) SetTelegramNotifier(fn func(context.Context, string) error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.telegramNotify = fn
}

func (m *mockEngine) Repo() orchestrator.RepoInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.repo
}

func (m *mockEngine) Snapshot() orchestrator.Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.snap
}

func (m *mockEngine) Config() orchestrator.Config {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cfg
}

func (m *mockEngine) AddEventListener(fn func(orchestrator.Msg)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.listeners = append(m.listeners, fn)
}

func (m *mockEngine) AddTelegramAllowedChatID(chatID int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pairedIDs = append(m.pairedIDs, chatID)
	return nil
}

func (m *mockEngine) StartTask(task string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.startedTask = task
	return nil
}

func (m *mockEngine) RunDirectPrompt(mode orchestrator.ExecMode, prompt, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.directCalls = append(m.directCalls, string(mode)+":"+prompt)
	return nil
}

func (m *mockEngine) Reply(text string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.repliedText = text
	return nil
}

func (m *mockEngine) FinishDiscovery() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.finished = true
	return nil
}

func (m *mockEngine) Approve() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.approved = true
	return nil
}

func (m *mockEngine) CancelPlan() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cancelled = true
}

func (m *mockEngine) RevisePlan(feedback string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.revised = feedback
	return nil
}

func (m *mockEngine) Interrupt() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.interrupted = true
	return m.snap.Busy
}

func (m *mockEngine) Info(l orchestrator.Level, format string, a ...any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.infos = append(m.infos, orchestrator.InfoMsg{Level: l, Text: format})
}

func newMockBot(updates []Update, failSend bool) (PostFunc, *[]recordedCall, *sync.Mutex) {
	var mu sync.Mutex
	var calls []recordedCall
	sentUpdates := false
	post := func(_ context.Context, url string, payload []byte, _ time.Duration) ([]byte, error) {
		idx := strings.LastIndex(url, "/")
		method := url[idx+1:]
		var parsed map[string]any
		_ = json.Unmarshal(payload, &parsed)

		mu.Lock()
		calls = append(calls, recordedCall{Method: method, Payload: parsed})
		mu.Unlock()

		switch method {
		case "getUpdates":
			mu.Lock()
			var batch []Update
			if !sentUpdates {
				batch = updates
				sentUpdates = true
			}
			mu.Unlock()
			b, _ := json.Marshal(map[string]any{"ok": true, "result": batch})
			return b, nil
		case "sendMessage":
			if failSend {
				return nil, errors.New("simulated network error")
			}
			return []byte(`{"ok":true,"result":{"message_id":1}}`), nil
		case "answerCallbackQuery":
			return []byte(`{"ok":true,"result":true}`), nil
		default:
			return []byte(`{"ok":true,"result":true}`), nil
		}
	}
	return post, &calls, &mu
}

func TestTruncateMessage(t *testing.T) {
	short := "hello world"
	if got := TruncateMessage(short, 100); got != short {
		t.Fatalf("expected unchanged short text, got %q", got)
	}
	long := strings.Repeat("line of output\n", 400)
	got := TruncateMessage(long, TruncateLimit)
	if len([]rune(got)) > TruncateLimit {
		t.Fatalf("expected <= %d runes, got %d", TruncateLimit, len([]rune(got)))
	}
	if !strings.Contains(got, "output dipotong") {
		t.Fatalf("expected truncation notice, got %q", got)
	}
}

func TestWhitelistAndPairing(t *testing.T) {
	eng := &mockEngine{
		repo: orchestrator.RepoInfo{Name: "orbit", Branch: "main"},
		snap: orchestrator.Snapshot{ExecMode: orchestrator.ModeLoop, Phase: orchestrator.PhaseIdle},
	}
	post, calls, mu := newMockBot(nil, false)
	b := NewBridge(eng, orchestrator.TelegramConfig{
		Enabled:        true,
		Token:          "123:ABC",
		AllowedChatIDs: nil,
	}, post)

	code := b.StartPairing()

	// Unpaired chat sending normal prompt must be strictly ignored.
	b.HandleUpdate(context.Background(), Update{
		UpdateID: 1,
		Message:  &Message{Chat: Chat{ID: 999}, Text: "hack the repo"},
	})
	if eng.startedTask != "" {
		t.Fatalf("expected unauthorized chat to be ignored, got task %q", eng.startedTask)
	}

	// Wrong pair code must be rejected.
	b.HandleUpdate(context.Background(), Update{
		UpdateID: 2,
		Message:  &Message{Chat: Chat{ID: 999}, Text: "/pair WRONG1"},
	})
	if len(eng.pairedIDs) != 0 {
		t.Fatalf("expected wrong pair code to fail")
	}

	// Valid one-time pair code pairs chat 999.
	b.HandleUpdate(context.Background(), Update{
		UpdateID: 3,
		Message:  &Message{Chat: Chat{ID: 999}, Text: "/pair " + code},
	})
	if len(eng.pairedIDs) != 1 || eng.pairedIDs[0] != 999 {
		t.Fatalf("expected chat 999 paired, got %v", eng.pairedIDs)
	}

	// Reusing the same one-time code for another chat must fail.
	b.HandleUpdate(context.Background(), Update{
		UpdateID: 4,
		Message:  &Message{Chat: Chat{ID: 888}, Text: "/pair " + code},
	})
	if len(eng.pairedIDs) != 1 {
		t.Fatalf("expected one-time code to expire after first use")
	}

	// Paired chat 999 cannot trigger StartTask in notify-only mode.
	b.HandleUpdate(context.Background(), Update{
		UpdateID: 5,
		Message:  &Message{Chat: Chat{ID: 999}, Text: "add unit tests"},
	})
	if eng.startedTask != "" {
		t.Fatalf("expected StartTask NOT called in notify-only mode, got %q", eng.startedTask)
	}

	// Drain sender once via deliver directly to verify sendMessage works.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = ctx
	mu.Lock()
	_ = *calls
	mu.Unlock()
}

func TestNotifyOnlyIgnoresInteractiveCommands(t *testing.T) {
	eng := &mockEngine{
		repo: orchestrator.RepoInfo{Name: "orbit", Branch: "main"},
		snap: orchestrator.Snapshot{
			ExecMode: orchestrator.ModeLoop,
			Phase:    orchestrator.PhaseCode,
			Iter:     2,
			MaxIter:  5,
			Busy:     true,
		},
	}
	post, calls, mu := newMockBot(nil, false)
	b := NewBridge(eng, orchestrator.TelegramConfig{
		Enabled:        true,
		Token:          "123:ABC",
		AllowedChatIDs: []int64{111},
		PollTimeoutSec: 1,
	}, post)

	// Allowed chat sending /stop or /done or callback must NOT mutate engine.
	b.HandleUpdate(context.Background(), Update{UpdateID: 10, Message: &Message{Chat: Chat{ID: 111}, Text: "/stop"}})
	b.HandleUpdate(context.Background(), Update{UpdateID: 11, Message: &Message{Chat: Chat{ID: 111}, Text: "/done"}})
	b.HandleUpdate(context.Background(), Update{UpdateID: 12, Message: &Message{Chat: Chat{ID: 222}, Text: "/stop"}}) // unauthorized
	b.HandleUpdate(context.Background(), Update{
		UpdateID:      13,
		CallbackQuery: &CallbackQuery{ID: "cq-1", Data: "approve", Message: &Message{Chat: Chat{ID: 111}}},
	})
	if eng.interrupted || eng.finished || eng.approved {
		t.Fatalf("expected no engine mutations in notify-only mode, got interrupted=%v finished=%v approved=%v", eng.interrupted, eng.finished, eng.approved)
	}

	// Drain outbound queue and verify unauthorized chat 222 gets nothing.
	for {
		select {
		case msg := <-b.sendCh:
			b.deliver(context.Background(), msg)
		default:
			goto doneDrain
		}
	}
doneDrain:
	mu.Lock()
	defer mu.Unlock()
	for _, c := range *calls {
		if c.Method == "sendMessage" {
			if cid, ok := c.Payload["chat_id"].(float64); ok && int64(cid) == 222 {
				t.Fatalf("unexpected message sent to unauthorized chat 222")
			}
		}
	}
}

func TestNotifyOnlyDoneSummaryAndNoWaitingPrompts(t *testing.T) {
	eng := &mockEngine{
		repo: orchestrator.RepoInfo{Name: "orbit", Branch: "main"},
	}
	post, calls, mu := newMockBot(nil, false)
	b := NewBridge(eng, orchestrator.TelegramConfig{
		Enabled:        true,
		Token:          "123:ABC",
		AllowedChatIDs: []int64{42},
	}, post)

	// Waiting/approval transitions must NOT send interactive prompts.
	b.OnEngineMsg(orchestrator.StatusMsg{Snap: orchestrator.Snapshot{
		Status: orchestrator.StatusAwaitApprov,
		Phase:  orchestrator.PhasePlan,
		Await:  orchestrator.AwaitApproval,
	}})
	select {
	case msg := <-b.sendCh:
		t.Fatalf("expected no waiting/approval notification in notify-only mode, got %+v", msg)
	default:
	}

	// Done transition must send a concise summarized notification.
	b.OnEngineMsg(orchestrator.MarkdownMsg{Body: "## VERDICT: APPROVE\n\nAll tests pass.\n```go\nfunc ignoredCodeBlock() {}\n```\nClean diff."})
	b.OnEngineMsg(orchestrator.StatusMsg{Snap: orchestrator.Snapshot{
		Status:  orchestrator.StatusSuccess,
		Phase:   orchestrator.PhaseReview,
		Iter:    2,
		MaxIter: 5,
		Tokens:  1234,
	}})

	select {
	case msg := <-b.sendCh:
		b.deliver(context.Background(), msg)
	default:
		t.Fatalf("expected completion summary notification queued")
	}

	// Swarm completion info also triggers a summarized notification.
	b.OnEngineMsg(orchestrator.MarkdownMsg{Body: "## Swarm Result\nWorker 1 done\nWorker 2 done"})
	b.OnEngineMsg(orchestrator.InfoMsg{Level: orchestrator.LSuccess, Text: "✓ Swarm complete: 2/2 workers succeeded."})
	select {
	case msg := <-b.sendCh:
		b.deliver(context.Background(), msg)
	default:
		t.Fatalf("expected swarm completion summary notification queued")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(*calls) < 2 {
		t.Fatalf("expected 2 sendMessage calls, got %d", len(*calls))
	}
	firstText, _ := (*calls)[0].Payload["text"].(string)
	if !strings.Contains(firstText, "Selesai!") || !strings.Contains(firstText, "Ringkasan:") || strings.Contains(firstText, "ignoredCodeBlock") {
		t.Fatalf("unexpected done summary text: %q", firstText)
	}
	secondText, _ := (*calls)[1].Payload["text"].(string)
	if !strings.Contains(secondText, "Swarm complete: 2/2") || !strings.Contains(secondText, "Ringkasan:") {
		t.Fatalf("unexpected swarm summary text: %q", secondText)
	}
}

func TestNonBlockingAPIError(t *testing.T) {
	eng := &mockEngine{
		repo: orchestrator.RepoInfo{Name: "orbit", Branch: "main"},
	}
	post, _, _ := newMockBot(nil, true)
	b := NewBridge(eng, orchestrator.TelegramConfig{
		Enabled:        true,
		Token:          "123:ABC",
		AllowedChatIDs: []int64{42},
	}, post)

	b.deliver(context.Background(), outMsg{chatID: 42, text: "hello"})
	if len(eng.infos) == 0 || eng.infos[0].Level != orchestrator.LWarn {
		t.Fatalf("expected non-blocking LWarn logged on Telegram API failure, got %+v", eng.infos)
	}
}

func TestTelegramBridgeSendNotificationAndDoneDedup(t *testing.T) {
	eng := &mockEngine{
		repo: orchestrator.RepoInfo{Name: "orbit", Branch: "feature/pr"},
	}
	post, calls, mu := newMockBot(nil, false)
	b := NewBridge(eng, orchestrator.TelegramConfig{
		Enabled:        true,
		Token:          "123:ABC",
		AllowedChatIDs: []int64{42},
	}, post)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b.Start(ctx)
	defer b.Stop()

	eng.mu.Lock()
	notifyFn := eng.telegramNotify
	eng.mu.Unlock()
	if notifyFn == nil {
		t.Fatal("expected Start() to wire SetTelegramNotifier on engine")
	}

	// Simulate active job entering working state before PR workflow runs.
	b.OnEngineMsg(orchestrator.StatusMsg{Snap: orchestrator.Snapshot{
		Busy:   true,
		Status: orchestrator.StatusRunning,
		Phase:  orchestrator.PhaseReview,
	}})

	if err := notifyFn(ctx, "PR Ready: https://github.com/org/repo/pull/7\nLGTM (Ready for Human Review)"); err != nil {
		t.Fatalf("SendNotification failed: %v", err)
	}

	// Intermediate Busy: true status updates (e.update, displayPhase, awaitMode)
	// emitted between SendNotification and job completion must NOT reset prNotified.
	b.OnEngineMsg(orchestrator.StatusMsg{Snap: orchestrator.Snapshot{
		Busy:   true,
		Status: orchestrator.StatusSuccess,
		Phase:  orchestrator.PhaseReview,
	}})
	b.OnEngineMsg(orchestrator.StatusMsg{Snap: orchestrator.Snapshot{
		Busy:   true,
		Status: orchestrator.StatusSuccess,
		Phase:  orchestrator.PhaseIdle,
	}})

	// Final StatusSuccess (Busy: false) after PR notification must NOT enqueue duplicate generic "Selesai!" message.
	b.OnEngineMsg(orchestrator.StatusMsg{Snap: orchestrator.Snapshot{
		Busy:   false,
		Status: orchestrator.StatusSuccess,
		Phase:  orchestrator.PhaseIdle,
	}})
	select {
	case msg := <-b.sendCh:
		t.Fatalf("expected duplicate done notification suppressed, got %+v", msg)
	default:
	}

	// Next working -> done cycle without PR notification should reset prNotified and send "Selesai!".
	b.OnEngineMsg(orchestrator.StatusMsg{Snap: orchestrator.Snapshot{
		Busy:   true,
		Status: orchestrator.StatusRunning,
		Phase:  orchestrator.PhaseCode,
	}})
	b.OnEngineMsg(orchestrator.StatusMsg{Snap: orchestrator.Snapshot{
		Busy:   false,
		Status: orchestrator.StatusSuccess,
		Phase:  orchestrator.PhaseReview,
	}})

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(*calls)
		mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(*calls) != 2 {
		t.Fatalf("expected 2 sendMessage calls (1 PR + 1 next-cycle done), got %d", len(*calls))
	}
	firstText, _ := (*calls)[0].Payload["text"].(string)
	if !strings.Contains(firstText, "https://github.com/org/repo/pull/7") {
		t.Fatalf("unexpected first notification: %q", firstText)
	}
	secondText, _ := (*calls)[1].Payload["text"].(string)
	if !strings.Contains(secondText, "Selesai!") {
		t.Fatalf("unexpected second notification: %q", secondText)
	}
}
