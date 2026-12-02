package telegram

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/LDKhangg/nexus-hub/internal/relay"
)

// MaxCallbackData is Telegram's limit for inline button callback data, in
// bytes.
const MaxCallbackData = 64

// Button is one inline keyboard button: it sends callback data, or, when
// URL is set instead, opens that link.
type Button struct {
	Text string
	Data string
	URL  string
}

// MessageOptions are the optional parts of a sendMessage call.
type MessageOptions struct {
	ThreadID *int64
	// Buttons is an inline keyboard, one slice per row.
	Buttons [][]Button
	// ReplyTo makes the message a reply to that message (0: none).
	ReplyTo int64
	// ForceReply asks the client to open a reply to this message.
	ForceReply bool
}

// WebhookInfo is the part of getWebhookInfo the CLI shows. The secret token
// is never returned by Telegram.
type WebhookInfo struct {
	URL                string   `json:"url"`
	PendingUpdateCount int64    `json:"pending_update_count"`
	LastErrorDate      int64    `json:"last_error_date,omitempty"`
	LastErrorMessage   string   `json:"last_error_message,omitempty"`
	MaxConnections     int64    `json:"max_connections,omitempty"`
	AllowedUpdates     []string `json:"allowed_updates,omitempty"`
}

type inlineButton struct {
	Text         string `json:"text"`
	CallbackData string `json:"callback_data,omitempty"`
	URL          string `json:"url,omitempty"`
}

type replyMarkup struct {
	InlineKeyboard [][]inlineButton `json:"inline_keyboard,omitempty"`
	ForceReply     bool             `json:"force_reply,omitempty"`
}

var errBadButton = &relay.DeliveryError{Code: "invalid_button"}

func keyboard(rows [][]Button) ([][]inlineButton, error) {
	out := make([][]inlineButton, 0, len(rows))
	for _, row := range rows {
		if len(row) == 0 {
			continue
		}
		r := make([]inlineButton, 0, len(row))
		for _, b := range row {
			if b.URL != "" {
				if b.Text == "" || units(b.Text) > 64 || b.Data != "" || len(b.URL) > 512 || !allowedButtonURL(b.URL) || !utf8.ValidString(b.URL) {
					return nil, errBadButton
				}
				r = append(r, inlineButton{Text: b.Text, URL: b.URL})
				continue
			}
			if b.Text == "" || units(b.Text) > 64 || b.Data == "" || len(b.Data) > MaxCallbackData || !utf8.ValidString(b.Data) {
				return nil, errBadButton
			}
			r = append(r, inlineButton{Text: b.Text, CallbackData: b.Data})
		}
		out = append(out, r)
	}
	return out, nil
}

// allowedButtonURL reports whether a URL button may open u: a Telegram
// link (topic jump) or a ClickUp task link.
func allowedButtonURL(u string) bool {
	return strings.HasPrefix(u, "https://t.me/") || strings.HasPrefix(u, "https://app.clickup.com/")
}

// token resolves the bot token; errors carry only a safe code.
func (c *Client) token(ctx context.Context, workspaceID, tokenRef string) (string, error) {
	if c.resolver == nil {
		return "", &relay.DeliveryError{Code: "missing_token"}
	}
	token, err := c.resolver.Resolve(ctx, workspaceID, tokenRef)
	if err != nil || token == "" {
		return "", &relay.DeliveryError{Code: secretCode(err)}
	}
	return token, nil
}

// DownloadFile resolves a Telegram file ID and downloads at most maxBytes.
// Returned errors contain fixed codes only.
func (c *Client) DownloadFile(ctx context.Context, workspaceID, tokenRef, fileID string, maxBytes int64) ([]byte, string, error) {
	fail := func(code string, retry bool) ([]byte, string, error) {
		return nil, "", &relay.DeliveryError{Code: code, Retryable: retry}
	}
	if fileID == "" || maxBytes <= 0 {
		return fail("invalid_file", false)
	}
	token, err := c.token(ctx, workspaceID, tokenRef)
	if err != nil {
		return nil, "", err
	}
	var file struct {
		Path string `json:"file_path"`
	}
	if err := c.do(ctx, token, "getFile", map[string]any{"file_id": fileID}, &file); err != nil {
		return nil, "", err
	}
	if file.Path == "" {
		return fail("file_unavailable", false)
	}
	base, err := url.Parse(c.baseURL)
	if err != nil || base.Scheme == "" || base.Host == "" {
		return fail("invalid_request", false)
	}
	base.Path = "/file/bot" + token + "/" + strings.TrimPrefix(file.Path, "/")
	base.RawQuery, base.Fragment = "", ""
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base.String(), nil)
	if err != nil {
		return fail("invalid_request", false)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fail("transport", true)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 500 {
		return fail("server", true)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fail("file_unavailable", false)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return fail("transport", true)
	}
	if int64(len(data)) > maxBytes {
		return fail("file_too_large", false)
	}
	mediaType := photoMediaType(file.Path, data)
	if mediaType == "" {
		return fail("unsupported_file_type", false)
	}
	return data, mediaType, nil
}

func photoMediaType(name string, data []byte) string {
	byExtension := map[string]string{
		".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png",
		".webp": "image/webp", ".gif": "image/gif",
	}[strings.ToLower(filepath.Ext(name))]
	if len(data) > 0 {
		detected := strings.TrimSpace(strings.Split(http.DetectContentType(data), ";")[0])
		switch detected {
		case "image/jpeg", "image/png", "image/webp", "image/gif":
			return detected
		}
	}
	return byExtension
}

// SendMessage sends plain text (no parse mode) with optional inline buttons
// and returns the message ID.
func (c *Client) SendMessage(ctx context.Context, workspaceID, tokenRef, chatID string, text string, opts MessageOptions) (int64, error) {
	token, err := c.token(ctx, workspaceID, tokenRef)
	if err != nil {
		return 0, err
	}
	if units(text) > MaxTextUnits {
		text = clip(text, MaxTextUnits-12) + " [truncated]"
	}
	payload := map[string]any{"chat_id": chatID, "text": text}
	if opts.ThreadID != nil {
		payload["message_thread_id"] = *opts.ThreadID
	}
	if opts.ReplyTo > 0 {
		payload["reply_parameters"] = map[string]any{"message_id": opts.ReplyTo, "allow_sending_without_reply": true}
	}
	switch {
	case len(opts.Buttons) > 0:
		kb, err := keyboard(opts.Buttons)
		if err != nil {
			return 0, err
		}
		payload["reply_markup"] = replyMarkup{InlineKeyboard: kb}
	case opts.ForceReply:
		payload["reply_markup"] = replyMarkup{ForceReply: true}
	}
	var result struct {
		MessageID int64 `json:"message_id"`
	}
	if err := c.do(ctx, token, "sendMessage", payload, &result); err != nil {
		return 0, err
	}
	if result.MessageID <= 0 {
		return 0, &relay.DeliveryError{Code: "missing_receipt", Retryable: true}
	}
	return result.MessageID, nil
}

// EditMessageText replaces the text of one message of the bot, keeping its
// inline keyboard unless buttons are given. Telegram's "message is not
// modified" (identical text) counts as success.
func (c *Client) EditMessageText(ctx context.Context, workspaceID, tokenRef, chatID string, messageID int64, text string, buttons [][]Button) error {
	token, err := c.token(ctx, workspaceID, tokenRef)
	if err != nil {
		return err
	}
	if units(text) > MaxTextUnits {
		text = clip(text, MaxTextUnits-12) + " [truncated]"
	}
	payload := map[string]any{"chat_id": chatID, "message_id": messageID, "text": text}
	if len(buttons) > 0 {
		kb, err := keyboard(buttons)
		if err != nil {
			return err
		}
		payload["reply_markup"] = replyMarkup{InlineKeyboard: kb}
	}
	return c.do(ctx, token, "editMessageText", payload, nil)
}

// EditReplyMarkup replaces a message's inline keyboard; nil buttons remove
// it.
func (c *Client) EditReplyMarkup(ctx context.Context, workspaceID, tokenRef, chatID string, messageID int64, buttons [][]Button) error {
	token, err := c.token(ctx, workspaceID, tokenRef)
	if err != nil {
		return err
	}
	kb, err := keyboard(buttons)
	if err != nil {
		return err
	}
	payload := map[string]any{"chat_id": chatID, "message_id": messageID, "reply_markup": map[string]any{"inline_keyboard": kb}}
	return c.do(ctx, token, "editMessageReplyMarkup", payload, nil)
}

// AnswerCallbackQuery stops the button's spinner and shows a short text.
func (c *Client) AnswerCallbackQuery(ctx context.Context, workspaceID, tokenRef, callbackID, text string) error {
	token, err := c.token(ctx, workspaceID, tokenRef)
	if err != nil {
		return err
	}
	if units(text) > 190 {
		text = clip(text, 190)
	}
	payload := map[string]any{"callback_query_id": callbackID}
	if text != "" {
		payload["text"] = text
	}
	return c.do(ctx, token, "answerCallbackQuery", payload, nil)
}

// SetWebhook registers the webhook URL with its secret token. The secret is
// sent only in the request body.
func (c *Client) SetWebhook(ctx context.Context, workspaceID, tokenRef, url, secretToken string, allowedUpdates []string) error {
	token, err := c.token(ctx, workspaceID, tokenRef)
	if err != nil {
		return err
	}
	payload := map[string]any{"url": url, "secret_token": secretToken, "allowed_updates": allowedUpdates}
	return c.do(ctx, token, "setWebhook", payload, nil)
}

// GetWebhookInfo returns the registered webhook state.
func (c *Client) GetWebhookInfo(ctx context.Context, workspaceID, tokenRef string) (WebhookInfo, error) {
	token, err := c.token(ctx, workspaceID, tokenRef)
	if err != nil {
		return WebhookInfo{}, err
	}
	var info WebhookInfo
	if err := c.do(ctx, token, "getWebhookInfo", map[string]any{}, &info); err != nil {
		return WebhookInfo{}, err
	}
	if units(info.LastErrorMessage) > 200 {
		info.LastErrorMessage = clip(info.LastErrorMessage, 200)
	}
	return info, nil
}

// DeleteWebhook removes the webhook; pending updates are kept.
func (c *Client) DeleteWebhook(ctx context.Context, workspaceID, tokenRef string) error {
	token, err := c.token(ctx, workspaceID, tokenRef)
	if err != nil {
		return err
	}
	return c.do(ctx, token, "deleteWebhook", map[string]any{"drop_pending_updates": false}, nil)
}

// maxUpdatesBytes bounds one getUpdates response (up to 100 updates).
const maxUpdatesBytes = 8 << 20

// GetUpdates long-polls getUpdates for the bot of tokenRef: updates with
// update_id >= offset (offset 0: every unconfirmed update), waiting up to
// timeoutSec seconds. Each update is returned raw. A call with offset
// confirms every update below it. The HTTP client's timeout must exceed
// timeoutSec. Errors are *relay.DeliveryError; "conflict" means a webhook
// is set (or another poller runs).
func (c *Client) GetUpdates(ctx context.Context, workspaceID, tokenRef string, offset int64, timeoutSec int, allowedUpdates []string) ([]json.RawMessage, error) {
	token, err := c.token(ctx, workspaceID, tokenRef)
	if err != nil {
		return nil, err
	}
	payload := map[string]any{"timeout": timeoutSec, "limit": 100, "allowed_updates": allowedUpdates}
	if offset > 0 {
		payload["offset"] = offset
	}
	var updates []json.RawMessage
	if err := c.doLimit(ctx, token, "getUpdates", payload, &updates, maxUpdatesBytes); err != nil {
		return nil, err
	}
	return updates, nil
}

// BotFingerprint returns a one-way digest of the bot token of tokenRef, so
// two integrations of the same bot can be told apart without keeping or
// logging the token.
func (c *Client) BotFingerprint(ctx context.Context, workspaceID, tokenRef string) (string, error) {
	token, err := c.token(ctx, workspaceID, tokenRef)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:]), nil
}

// do posts one Bot API method. Errors are *relay.DeliveryError with a safe
// code; the token and the provider's text never appear in them.
func (c *Client) do(ctx context.Context, token, method string, payload any, result any) error {
	return c.doLimit(ctx, token, method, payload, result, 64<<10)
}

// doLimit is do with a response size limit. HTTP 409 on getUpdates (a
// webhook is set, or another getUpdates poller) is the code "conflict".
func (c *Client) doLimit(ctx context.Context, token, method string, payload any, result any, limit int64) error {
	fail := func(code string, retry bool, after time.Duration) error {
		return &relay.DeliveryError{Code: code, Retryable: retry, RetryAfter: after}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fail("invalid_request", false, 0)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/bot"+token+"/"+method, bytes.NewReader(body))
	if err != nil {
		return fail("invalid_request", false, 0)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return fail("transport", true, 0)
	}
	defer resp.Body.Close()
	var envelope struct {
		OK         bool            `json:"ok"`
		ErrorCode  int             `json:"error_code"`
		Desc       string          `json:"description"`
		Result     json.RawMessage `json:"result"`
		Parameters struct {
			RetryAfter int64 `json:"retry_after"`
		} `json:"parameters"`
	}
	decodeErr := json.NewDecoder(io.LimitReader(resp.Body, limit)).Decode(&envelope)
	code := resp.StatusCode
	if envelope.ErrorCode != 0 {
		code = envelope.ErrorCode
	}
	switch {
	case code == 429:
		after := time.Duration(envelope.Parameters.RetryAfter) * time.Second
		if after < 0 {
			after = 0
		}
		return fail("rate_limited", true, after)
	case code >= 500:
		return fail("server", true, 0)
	case code == http.StatusConflict && method == "getUpdates":
		return fail("conflict", true, 0)
	case code == http.StatusBadRequest && method == "editMessageText" &&
		strings.Contains(strings.ToLower(envelope.Desc), "message is not modified"):
		return nil // the message already shows this text: the edit is done
	case (code == http.StatusBadRequest || code == http.StatusForbidden) && topicCode(envelope.Desc) != "":
		return fail(topicCode(envelope.Desc), false, 0)
	case code < 200 || code >= 300:
		return fail("rejected", false, 0)
	case decodeErr != nil:
		return fail("invalid_response", true, 0)
	case !envelope.OK:
		return fail("rejected", false, 0)
	}
	if result != nil && len(envelope.Result) > 0 {
		if json.Unmarshal(envelope.Result, result) != nil {
			return fail("invalid_response", false, 0)
		}
	}
	return nil
}

// Fixed codes for the Bot API failures a forum topic step can hit. They are
// derived from Telegram's description text, which is never kept or returned.
const (
	CodeTopicNotForum   = "topic_not_forum"
	CodeTopicNoRights   = "topic_no_rights"
	CodeTopicClosed     = "topic_closed"
	CodeThreadNotFound  = "thread_not_found"
	CodeTopicNotChanged = "topic_not_modified"
)

// topicCode maps a Bot API error description to a fixed topic code, or "".
func topicCode(desc string) string {
	d := strings.ToLower(desc)
	switch {
	case strings.Contains(d, "not a forum"):
		return CodeTopicNotForum
	case strings.Contains(d, "not enough rights"):
		return CodeTopicNoRights
	case strings.Contains(d, "topic_closed"):
		return CodeTopicClosed
	case strings.Contains(d, "topic_not_modified"):
		return CodeTopicNotChanged
	case strings.Contains(d, "message thread not found"), strings.Contains(d, "topic_id_invalid"):
		return CodeThreadNotFound
	}
	return ""
}

// CreateForumTopic creates a topic in a forum chat and returns its thread
// ID. The name is never logged.
func (c *Client) CreateForumTopic(ctx context.Context, workspaceID, tokenRef, chatID, name string) (int64, error) {
	token, err := c.token(ctx, workspaceID, tokenRef)
	if err != nil {
		return 0, err
	}
	if units(name) > 128 {
		name = clip(name, 128)
	}
	var result struct {
		ThreadID int64 `json:"message_thread_id"`
	}
	if err := c.do(ctx, token, "createForumTopic", map[string]any{"chat_id": chatID, "name": name}, &result); err != nil {
		return 0, err
	}
	if result.ThreadID <= 0 {
		return 0, &relay.DeliveryError{Code: "invalid_response"}
	}
	return result.ThreadID, nil
}

// EditForumTopic renames a topic. changed is false when the topic already
// had that name. The name is never logged.
func (c *Client) EditForumTopic(ctx context.Context, workspaceID, tokenRef, chatID string, threadID int64, name string) (bool, error) {
	token, err := c.token(ctx, workspaceID, tokenRef)
	if err != nil {
		return false, err
	}
	if units(name) > 128 {
		name = clip(name, 128)
	}
	err = c.do(ctx, token, "editForumTopic", map[string]any{"chat_id": chatID, "message_thread_id": threadID, "name": name}, nil)
	if ErrorCode(err) == CodeTopicNotChanged {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// PinChatMessage pins one message of the chat without a notification.
func (c *Client) PinChatMessage(ctx context.Context, workspaceID, tokenRef, chatID string, messageID int64) error {
	token, err := c.token(ctx, workspaceID, tokenRef)
	if err != nil {
		return err
	}
	return c.do(ctx, token, "pinChatMessage", map[string]any{"chat_id": chatID, "message_id": messageID, "disable_notification": true}, nil)
}

// CloseForumTopic closes a topic; closing a closed topic succeeds.
func (c *Client) CloseForumTopic(ctx context.Context, workspaceID, tokenRef, chatID string, threadID int64) error {
	return c.topicState(ctx, workspaceID, tokenRef, "closeForumTopic", chatID, threadID)
}

// ReopenForumTopic reopens a topic; reopening an open topic succeeds.
func (c *Client) ReopenForumTopic(ctx context.Context, workspaceID, tokenRef, chatID string, threadID int64) error {
	return c.topicState(ctx, workspaceID, tokenRef, "reopenForumTopic", chatID, threadID)
}

// DeleteForumTopic deletes a topic with all its messages. A topic that no
// longer exists fails with CodeThreadNotFound.
func (c *Client) DeleteForumTopic(ctx context.Context, workspaceID, tokenRef, chatID string, threadID int64) error {
	token, err := c.token(ctx, workspaceID, tokenRef)
	if err != nil {
		return err
	}
	return c.do(ctx, token, "deleteForumTopic", map[string]any{"chat_id": chatID, "message_thread_id": threadID}, nil)
}

func (c *Client) topicState(ctx context.Context, workspaceID, tokenRef, method, chatID string, threadID int64) error {
	token, err := c.token(ctx, workspaceID, tokenRef)
	if err != nil {
		return err
	}
	err = c.do(ctx, token, method, map[string]any{"chat_id": chatID, "message_thread_id": threadID}, nil)
	if ErrorCode(err) == CodeTopicNotChanged {
		return nil
	}
	return err
}

// ErrorCode returns the safe code of a client error, or "unknown".
func ErrorCode(err error) string {
	var de *relay.DeliveryError
	if errors.As(err, &de) && de.Code != "" {
		return de.Code
	}
	return "unknown"
}

// chatIDString formats a numeric chat ID for the Bot API.
func chatIDString(id int64) string { return strconv.FormatInt(id, 10) }
