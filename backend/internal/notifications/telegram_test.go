package notifications

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

// fakeToken is deliberately distinctive so the assertions below can't
// accidentally pass by matching some other substring of the error message.
const fakeToken = "super-secret-token-12345"

// alwaysFailTransport is an http.RoundTripper that fails every request at
// the transport level — the same class of failure (DNS, connection refused,
// TLS, deadline) that net/http reports back as a *url.Error embedding the
// full request URL, including anything in its path.
type alwaysFailTransport struct{}

func (alwaysFailTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("connect: connection refused")
}

// TestBotClient_SendMessage_TransportFailure_DoesNotLeakToken is the SEC-001
// regression test: a routine transport-level failure (no attacker required —
// DNS hiccup, connection refused, TLS error, deadline exceeded all land
// here) must never surface the bot token in the error SendMessage returns,
// because that error is logged verbatim by Consumer.Handle (see
// consumer.go) and container stdout is scraped into Loki/Grafana per
// docs/architecture.md. Before the fix, c.httpClient.Do's *url.Error carried
// the full request URL — token included — straight into the returned error;
// this test fails against that code and passes once SendMessage sanitizes
// the error via sanitizeTransportError.
func TestBotClient_SendMessage_TransportFailure_DoesNotLeakToken(t *testing.T) {
	client := &BotClient{
		httpClient: &http.Client{Transport: alwaysFailTransport{}},
		token:      fakeToken,
	}

	err := client.SendMessage(context.Background(), 12345, "hello")
	if err == nil {
		t.Fatal("expected SendMessage to return an error for a failing transport")
	}

	if strings.Contains(err.Error(), fakeToken) {
		t.Fatalf("SendMessage error leaks the bot token: %q", err.Error())
	}
}

// TestBotClient_SendMessage_MalformedRequestURL_DoesNotLeakToken covers the
// other error path that can carry a *url.Error: http.NewRequestWithContext
// itself, when the constructed URL fails to parse. A token containing a
// character url.Parse rejects (verified experimentally — an ASCII DEL
// control character) reproduces this without any network access.
func TestBotClient_SendMessage_MalformedRequestURL_DoesNotLeakToken(t *testing.T) {
	const badToken = fakeToken + "\x7f"
	client := &BotClient{
		httpClient: &http.Client{Transport: alwaysFailTransport{}},
		token:      badToken,
	}

	err := client.SendMessage(context.Background(), 12345, "hello")
	if err == nil {
		t.Fatal("expected SendMessage to return an error for a malformed request URL")
	}

	if strings.Contains(err.Error(), fakeToken) {
		t.Fatalf("SendMessage error leaks the bot token: %q", err.Error())
	}
}

func TestSanitizeTransportError_NonURLError_PassesThroughUnchanged(t *testing.T) {
	plain := errors.New("some non-url error")
	got := sanitizeTransportError(plain)
	if got != plain {
		t.Fatalf("expected sanitizeTransportError to pass through a non-*url.Error unchanged, got %v", got)
	}
}
