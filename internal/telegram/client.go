package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// MaxMessageLen is Telegram's hard limit per sendMessage text.
	MaxMessageLen = 4096
	// TruncateLimit leaves room for header/suffix when truncating long outputs.
	TruncateLimit = 3500
	defaultAPIURL = "https://api.telegram.org"
)

// PostFunc executes an HTTP POST request and returns the response body.
// Injected in tests to avoid importing net/http (Clean-ToS compliance).
type PostFunc func(ctx context.Context, url string, payload []byte, timeout time.Duration) ([]byte, error)

// Client is a lightweight Telegram Bot API client backed by curl.
type Client struct {
	token   string
	baseURL string
	post    PostFunc
}

// NewClient creates a Telegram Bot API client using curl by default.
func NewClient(token string, post PostFunc) *Client {
	if post == nil {
		post = defaultCurlPost
	}
	return &Client{
		token:   strings.TrimSpace(token),
		baseURL: defaultAPIURL,
		post:    post,
	}
}

func defaultCurlPost(ctx context.Context, url string, payload []byte, timeout time.Duration) ([]byte, error) {
	secs := int(timeout.Seconds())
	if secs <= 0 {
		secs = 15
	}
	cmd := exec.CommandContext(ctx, "curl",
		"-sS",
		"--max-time", strconv.Itoa(secs),
		"-X", "POST",
		"-H", "Content-Type: application/json",
		"--data-binary", "@-",
		url,
	)
	cmd.Stdin = bytes.NewReader(payload)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errBuf.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("curl %s: %s", redactToken(url), msg)
	}
	return out.Bytes(), nil
}

func redactToken(u string) string {
	idx := strings.Index(u, "/bot")
	if idx < 0 {
		return u
	}
	rest := u[idx+4:]
	slash := strings.IndexByte(rest, '/')
	if slash < 0 {
		return u[:idx+4] + "***"
	}
	return u[:idx+4] + "***" + rest[slash:]
}

func (c *Client) endpoint(method string) string {
	return strings.TrimRight(c.baseURL, "/") + "/bot" + c.token + "/" + method
}

func (c *Client) call(ctx context.Context, method string, reqBody any, out any, timeout time.Duration) error {
	if c.token == "" {
		return errors.New("telegram bot token is empty")
	}
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return err
	}
	raw, err := c.post(ctx, c.endpoint(method), payload, timeout)
	if err != nil {
		return err
	}
	var env apiEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("telegram %s invalid json: %w", method, err)
	}
	if !env.OK {
		return fmt.Errorf("telegram %s error (%d): %s", method, env.ErrorCode, env.Description)
	}
	if out != nil && len(env.Result) > 0 {
		if err := json.Unmarshal(env.Result, out); err != nil {
			return fmt.Errorf("telegram %s decode result: %w", method, err)
		}
	}
	return nil
}

type apiEnvelope struct {
	OK          bool            `json:"ok"`
	ErrorCode   int             `json:"error_code,omitempty"`
	Description string          `json:"description,omitempty"`
	Result      json.RawMessage `json:"result,omitempty"`
}

// Update represents a Telegram Bot API Update object.
type Update struct {
	UpdateID      int64          `json:"update_id"`
	Message       *Message       `json:"message,omitempty"`
	CallbackQuery *CallbackQuery `json:"callback_query,omitempty"`
}

// Message represents a Telegram message.
type Message struct {
	MessageID int64  `json:"message_id"`
	Chat      Chat   `json:"chat"`
	Text      string `json:"text,omitempty"`
}

// Chat represents a Telegram chat.
type Chat struct {
	ID   int64  `json:"id"`
	Type string `json:"type,omitempty"`
}

// CallbackQuery represents an inline keyboard button press.
type CallbackQuery struct {
	ID      string   `json:"id"`
	Message *Message `json:"message,omitempty"`
	Data    string   `json:"data,omitempty"`
}

// InlineKeyboardButton defines a single inline button.
type InlineKeyboardButton struct {
	Text         string `json:"text"`
	CallbackData string `json:"callback_data,omitempty"`
}

// InlineKeyboardMarkup defines an inline keyboard grid.
type InlineKeyboardMarkup struct {
	InlineKeyboard [][]InlineKeyboardButton `json:"inline_keyboard"`
}

// SendMessageRequest is the payload for sendMessage.
type SendMessageRequest struct {
	ChatID      int64                 `json:"chat_id"`
	Text        string                `json:"text"`
	ReplyMarkup *InlineKeyboardMarkup `json:"reply_markup,omitempty"`
}

// GetUpdatesRequest is the payload for getUpdates.
type GetUpdatesRequest struct {
	Offset         int64    `json:"offset,omitempty"`
	Timeout        int      `json:"timeout,omitempty"`
	AllowedUpdates []string `json:"allowed_updates,omitempty"`
}

// AnswerCallbackQueryRequest is the payload for answerCallbackQuery.
type AnswerCallbackQueryRequest struct {
	CallbackQueryID string `json:"callback_query_id"`
	Text            string `json:"text,omitempty"`
}

// GetUpdates long-polls Telegram for new updates.
func (c *Client) GetUpdates(ctx context.Context, offset int64, timeoutSec int) ([]Update, error) {
	if timeoutSec <= 0 {
		timeoutSec = 25
	}
	req := GetUpdatesRequest{
		Offset:         offset,
		Timeout:        timeoutSec,
		AllowedUpdates: []string{"message", "callback_query"},
	}
	var updates []Update
	httpTimeout := time.Duration(timeoutSec+10) * time.Second
	if err := c.call(ctx, "getUpdates", req, &updates, httpTimeout); err != nil {
		return nil, err
	}
	return updates, nil
}

// SendMessage sends a text message (automatically truncating if exceeding Telegram limits).
func (c *Client) SendMessage(ctx context.Context, req SendMessageRequest) error {
	req.Text = TruncateMessage(req.Text, TruncateLimit)
	return c.call(ctx, "sendMessage", req, nil, 15*time.Second)
}

// AnswerCallbackQuery acknowledges an inline keyboard callback.
func (c *Client) AnswerCallbackQuery(ctx context.Context, callbackID, text string) error {
	req := AnswerCallbackQueryRequest{
		CallbackQueryID: callbackID,
		Text:            text,
	}
	return c.call(ctx, "answerCallbackQuery", req, nil, 10*time.Second)
}

// TruncateMessage cuts text cleanly at maxLen runes and appends a truncation notice.
func TruncateMessage(text string, maxLen int) string {
	if maxLen <= 0 {
		maxLen = TruncateLimit
	}
	if utf8.RuneCountInString(text) <= maxLen {
		return text
	}
	const suffix = "\n\n… (output dipotong; lihat TUI/log untuk detail lengkap)"
	budget := maxLen - utf8.RuneCountInString(suffix)
	if budget < 64 {
		budget = 64
	}
	runes := []rune(text)
	if len(runes) <= budget {
		return text
	}
	cut := string(runes[:budget])
	if nl := strings.LastIndex(cut, "\n"); nl > len(cut)/2 {
		cut = cut[:nl]
	}
	return strings.TrimRight(cut, " \t\r\n") + suffix
}
