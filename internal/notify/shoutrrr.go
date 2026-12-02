// Package notify delivers the notifications that the rest of the app writes to the store, and retries failed
// deliveries. It keeps the secrets in notification URLs out of every error it stores or returns.
package notify

import (
	"errors"
	"fmt"
	"strings"

	"github.com/containrrr/shoutrrr/pkg/router"
	"github.com/containrrr/shoutrrr/pkg/types"
)

// Sender delivers one message to one notification URL.
type Sender interface {
	Send(url, title, message string) error
}

// ShoutrrrSender is the production Sender. Its errors aren't redacted: the Notifier redacts them.
type ShoutrrrSender struct{}

func (ShoutrrrSender) Send(url, title, message string) error {
	sender, err := router.New(nil, url)
	if err != nil {
		return err
	}
	params := types.Params{}
	params.SetTitle(title)
	return errors.Join(sender.Send(message, &params)...)
}

// ValidateURL reports whether shoutrrr can build a sender for url, without sending anything. Its error is redacted,
// so that it can be shown and logged.
func ValidateURL(url string) error {
	if strings.TrimSpace(url) == "" {
		return errors.New("notify: the notification URL is empty")
	}
	if _, err := router.New(nil, url); err != nil {
		return fmt.Errorf("notify: invalid notification URL: %s", Redact(err.Error(), []string{url}))
	}
	return nil
}
