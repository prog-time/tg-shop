package notifications

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// telegramSendTimeout bounds every sendMessage call — per the project's
// integration rule that every outbound call sets an explicit timeout rather
// than relying on the default (net/http's zero value is "no timeout" at
// all). 10s comfortably covers the Bot API's normal latency without letting
// one stalled customer notification block the consumer indefinitely.
const telegramSendTimeout = 10 * time.Second

// BotClient is the production TelegramClient: a single net/http POST to the
// Bot API's sendMessage method per call. No Bot API SDK dependency — issue
// #8 only needs this one method.
type BotClient struct {
	httpClient *http.Client
	token      string
}

// NewBotClient builds a BotClient. token is cfg.BotToken — already loaded
// and validated non-empty by config.Config.RequireAuth() before worker
// starts (see cmd/worker/main.go). Never logged.
func NewBotClient(token string) *BotClient {
	return &BotClient{
		httpClient: &http.Client{Timeout: telegramSendTimeout},
		token:      token,
	}
}

var _ TelegramClient = (*BotClient)(nil)

type sendMessageRequest struct {
	ChatID int64  `json:"chat_id"`
	Text   string `json:"text"`
}

type telegramAPIResponse struct {
	OK          bool   `json:"ok"`
	Description string `json:"description"`
}

// SendMessage POSTs to https://api.telegram.org/bot<token>/sendMessage with
// a JSON body {"chat_id": ..., "text": ...}. A non-2xx HTTP status, or a 2xx
// response body with "ok": false (the Bot API's shape for some
// application-level errors, e.g. a user who blocked the bot), is treated as
// a failure — Consumer.Handle routes that through retry/DLQ instead of
// marking the event dispatched.
func (c *BotClient) SendMessage(ctx context.Context, chatID int64, text string) error {
	body, err := json.Marshal(sendMessageRequest{ChatID: chatID, Text: text})
	if err != nil {
		return fmt.Errorf("marshal sendMessage request: %w", err)
	}

	reqURL := "https://api.telegram.org/bot" + c.token + "/sendMessage"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, strings.NewReader(string(body)))
	if err != nil {
		// http.NewRequestWithContext parses reqURL via url.Parse. On a
		// malformed URL that returns a *url.Error whose Error() string
		// embeds the raw URL verbatim (including c.token) — confirmed by
		// experiment, not assumed. Sanitize here too, not just on the Do
		// error path below, or a bad token could still leak into logs.
		return fmt.Errorf("build sendMessage request: %w", sanitizeTransportError(err))
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		// c.httpClient.Do returns a *url.Error on any transport-level
		// failure (DNS, connection refused, TLS, context deadline — all
		// routine operational events, not just attacker-triggered ones).
		// Its Error() string embeds the full request URL, including
		// c.token, verbatim — stdlib's redaction only strips
		// "user:pass@host" userinfo, never path segments. Never let that
		// raw error (or its message) escape this function: it ends up
		// logged by Consumer.Handle (see consumer.go), and container
		// stdout is scraped into Loki/Grafana per docs/architecture.md.
		return fmt.Errorf("sendMessage: request failed: %w", sanitizeTransportError(err))
	}
	defer func() { _ = resp.Body.Close() }()

	var parsed telegramAPIResponse
	if decodeErr := json.NewDecoder(resp.Body).Decode(&parsed); decodeErr != nil {
		if resp.StatusCode/100 != 2 {
			return fmt.Errorf("sendMessage: status %d", resp.StatusCode)
		}
		return fmt.Errorf("sendMessage: decode response: %w", decodeErr)
	}
	if resp.StatusCode/100 != 2 || !parsed.OK {
		return fmt.Errorf("sendMessage: status %d, description %q", resp.StatusCode, parsed.Description)
	}
	return nil
}

// sanitizeTransportError strips the request URL — and with it the bot
// token embedded in its path — out of any *url.Error before it can reach a
// log line. net/http and net/url wrap virtually every request-construction
// and transport-level failure in a *url.Error whose Error() string is
// "<Op> \"<URL>\": <Err>"; the stdlib's own redaction only masks
// "user:pass@host" userinfo, never path segments, so the token would
// otherwise survive verbatim. Rebuilding the message from Op and Err alone
// (never URL) keeps the failure reason (timeout, connection refused, DNS,
// malformed URL, ...) while dropping the one field that can carry the
// secret. Errors that aren't a *url.Error are returned unchanged — they
// have no URL field to begin with.
func sanitizeTransportError(err error) error {
	var uerr *url.Error
	if errors.As(err, &uerr) {
		return fmt.Errorf("%s: %w", uerr.Op, uerr.Err)
	}
	return err
}
