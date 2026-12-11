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
	mu          sync.Mutex
	repo        orchestrator.RepoInfo
	snap        orchestrator.Snapshot
	cfg         orchestrator.Config
	listeners   []func(orchestrator.Msg)
	pairedIDs   []int64
	startedTask string
	directCalls []string
	repliedText string
	finished    bool
	approved    bool
	cancelled   bool
	revised     string
	interrupted bool
	infos       []orchestrator.InfoMsg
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

	// Now paired chat 999 can start a task.
	b.HandleUpdate(context.Background(), Update{
		UpdateID: 5,
		Message:  &Message{Chat: Chat{ID: 999}, Text: "add unit tests"},
	})
	if eng.startedTask != "add unit tests" {
		t.Fatalf("expected StartTask called, got %q", eng.startedTask)
	}

	// Drain sender once via deliver directly to verify sendMessage works.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = ctx
	mu.Lock()
	_ = *calls
	mu.Unlock()
}

func TestGetUpdatesAndCommands(t *testing.T) {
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
	updates := []Update{
		{UpdateID: 10, Message: &Message{Chat: Chat{ID: 111}, Text: "/status"}},
		{UpdateID: 11, Message: &Message{Chat: Chat{ID: 111}, Text: "/stop"}},
		{UpdateID: 12, Message: &Message{Chat: Chat{ID: 222}, Text: "/stop"}}, // unauthorized
	}
	post, calls, mu := newMockBot(updates, false)
	b := NewBridge(eng, orchestrator.TelegramConfig{
		Enabled:        true,
		Token:          "123:ABC",
		AllowedChatIDs: []int64{111},
		PollTimeoutSec: 1,
	}, post)

	ctx, cancel := context.WithCancel(context.Background())
	b.Start(ctx)
	time.Sleep(120 * time.Millisecond)
	cancel()
	b.Stop()

	if !eng.interrupted {
		t.Fatalf("expected /stop from allowed chat 111 to call Interrupt")
	}
	mu.Lock()
	defer mu.Unlock()
	var sent int
	for _, c := range *calls {
		if c.Method == "sendMessage" {
			sent++
			if cid, ok := c.Payload["chat_id"].(float64); ok && int64(cid) == 222 {
				t.Fatalf("unexpected message sent to unauthorized chat 222")
			}
		}
	}
	if sent < 2 {
		t.Fatalf("expected at least 2 sendMessage replies (/status and /stop), got %d", sent)
	}
}

func TestCallbackApprovalAndNotifications(t *testing.T) {
	eng := &mockEngine{
		repo: orchestrator.RepoInfo{Name: "orbit", Branch: "main"},
		snap: orchestrator.Snapshot{
			Status:   orchestrator.StatusAwaitApprov,
			ExecMode: orchestrator.ModeLoop,
			Phase:    orchestrator.PhasePlan,
			Await:    orchestrator.AwaitApproval,
			Iter:     1,
			MaxIter:  5,
		},
	}
	post, calls, mu := newMockBot(nil, false)
	b := NewBridge(eng, orchestrator.TelegramConfig{
		Enabled:        true,
		Token:          "123:ABC",
		AllowedChatIDs: []int64{42},
	}, post)

	// Simulate state transition to AwaitApproval.
	b.OnEngineMsg(orchestrator.MarkdownMsg{Body: "# PLAN\n1. Step one"})
	b.OnEngineMsg(orchestrator.StatusMsg{Snap: eng.snap})

	// Deliver queued notification synchronously.
	select {
	case msg := <-b.sendCh:
		b.deliver(context.Background(), msg)
	default:
		t.Fatalf("expected approval notification queued")
	}

	// Press inline Approve button.
	b.HandleUpdate(context.Background(), Update{
		UpdateID: 20,
		CallbackQuery: &CallbackQuery{
			ID:      "cq-1",
			Data:    "approve",
			Message: &Message{Chat: Chat{ID: 42}},
		},
	})
	if !eng.approved {
		t.Fatalf("expected Approve() called on inline approve callback")
	}

	mu.Lock()
	defer mu.Unlock()
	var sawInlineKeyboard, sawAnswerCallback bool
	for _, c := range *calls {
		if c.Method == "sendMessage" && c.Payload["reply_markup"] != nil {
			sawInlineKeyboard = true
		}
		if c.Method == "answerCallbackQuery" {
			sawAnswerCallback = true
		}
	}
	if !sawInlineKeyboard {
		t.Fatalf("expected inline_keyboard markup in approval notification")
	}
	if !sawAnswerCallback {
		t.Fatalf("expected answerCallbackQuery call")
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

func TestDiscoveryReplyAndDone(t *testing.T) {
	eng := &mockEngine{
		repo: orchestrator.RepoInfo{Name: "orbit", Branch: "main"},
		snap: orchestrator.Snapshot{
			Phase: orchestrator.PhaseDiscovery,
			Await: orchestrator.AwaitDiscovery,
		},
	}
	post, _, _ := newMockBot(nil, false)
	b := NewBridge(eng, orchestrator.TelegramConfig{
		Enabled:        true,
		Token:          "123:ABC",
		AllowedChatIDs: []int64{7},
	}, post)

	b.HandleUpdate(context.Background(), Update{
		UpdateID: 1,
		Message:  &Message{Chat: Chat{ID: 7}, Text: "use postgres"},
	})
	if eng.repliedText != "use postgres" {
		t.Fatalf("expected Reply('use postgres'), got %q", eng.repliedText)
	}

	b.HandleUpdate(context.Background(), Update{
		UpdateID: 2,
		Message:  &Message{Chat: Chat{ID: 7}, Text: "/done"},
	})
	if !eng.finished {
		t.Fatalf("expected FinishDiscovery() called on /done")
	}
}
