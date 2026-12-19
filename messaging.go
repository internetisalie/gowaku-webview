package webview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// DefaultMaxMessageBytes is the default maximum JSON payload size for opt-in JS messaging (64 KiB).
const DefaultMaxMessageBytes = 64 * 1024

var (
	// ErrMessagingDisabled is returned when PostMessage is called without WithMessaging enabled.
	ErrMessagingDisabled = errors.New("webview: javascript messaging is disabled")
	// ErrMessageTooLarge is returned when a message payload exceeds the configured MaxBytes limit.
	ErrMessageTooLarge = errors.New("webview: message payload exceeds size limit")
	// ErrUnauthorizedMessage is returned when no authorized document is active for messaging.
	ErrUnauthorizedMessage = errors.New("webview: no authorized document for messaging")
)

// MessagingConfig configures opt-in, structured, asynchronous JS <-> Go messaging.
type MessagingConfig struct {
	// MaxBytes bounds both incoming and outgoing JSON payloads in UTF-8 bytes (defaults to 64 KiB).
	// A payload over it is refused with an error on the side that posts it, never truncated.
	MaxBytes int
	// Origin restricts messaging to an exact origin (scheme://host[:port]).
	// If empty, the controller's ephemeral ResourceProvider origin is used.
	Origin string
}

// Message is a structured asynchronous message received from an authorized document.
type Message struct {
	Channel string
	Origin  string
	DocGen  uint32
	Payload json.RawMessage
}

// MessageHandler handles an incoming structured message asynchronously.
// Its ctx is canceled immediately if the view navigates away or closes.
type MessageHandler func(ctx context.Context, msg Message)

func normalizeOrigin(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func validateChannel(ch string) error {
	if ch == "" || strings.Contains(ch, ":") || len(ch) >= 256 {
		return fmt.Errorf("webview: invalid message channel %q", ch)
	}
	return nil
}
