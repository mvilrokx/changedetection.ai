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

// Message is one notification as a service shows it.
type Message struct {
	Title, Body string
	// Page is the monitored page, which tapping the notification opens. App is the monitor in the app, which a button
	// opens. Both are empty when the notification isn't about one monitor, and only ntfy shows them.
	Page, App string
}

// Sender delivers one message to one notification URL.
type Sender interface {
	Send(url string, msg Message) error
}

// ShoutrrrSender is the production Sender. Its errors aren't redacted: the Notifier redacts them.
type ShoutrrrSender struct{}

func (ShoutrrrSender) Send(url string, msg Message) error {
	sender, err := router.New(nil, url)
	if err != nil {
		return err
	}
	params := types.Params{}
	params.SetTitle(msg.Title)
	// Each service takes only its own settings, so the links go to ntfy alone.
	if strings.HasPrefix(url, "ntfy://") {
		if msg.Page != "" {
			params["click"] = msg.Page
		}
		if actions := ntfyActions(msg); actions != "" {
			params["actions"] = actions
		}
	}
	return errors.Join(sender.Send(msg.Body, &params)...)
}

// ntfyActions are the alert's buttons, in ntfy's short form: the watched page first, then the monitor in the app. Not
// every ntfy app opens the page when the alert is tapped, so the page gets a button too. The short form separates
// fields with commas and buttons with semicolons, so a page address with either gets no button; a tap still opens it.
func ntfyActions(msg Message) string {
	var buttons []string
	if msg.Page != "" && !strings.ContainsAny(msg.Page, ",;") {
		buttons = append(buttons, "view, Open the page, "+msg.Page)
	}
	if msg.App != "" {
		buttons = append(buttons, "view, Open in the app, "+msg.App)
	}
	return strings.Join(buttons, "; ")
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
